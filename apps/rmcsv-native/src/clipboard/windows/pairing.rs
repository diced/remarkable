use super::{
    Action,
    link::Update,
    store::{self, Peer, Store},
    transport,
};
use anyhow::{Result, bail, ensure};
use std::sync::atomic::{AtomicU64, Ordering};
use tokio::{
    io::AsyncBufReadExt,
    sync::{mpsc, oneshot},
    time::{Duration, timeout},
};

#[derive(Clone, PartialEq)]
pub(crate) struct Prompt {
    pub id: u64,
    pub message: String,
    pub initial: Option<String>,
    pub button: &'static str,
}

type Sender = mpsc::Sender<Update>;

async fn ask(
    tx: &Sender,
    message: impl Into<String>,
    initial: Option<String>,
    button: &'static str,
) -> Result<String> {
    static NEXT: AtomicU64 = AtomicU64::new(1);
    let (reply, rx) = oneshot::channel();
    let prompt = Prompt {
        id: NEXT.fetch_add(1, Ordering::Relaxed),
        message: message.into(),
        initial,
        button,
    };
    tx.send(Update::Prompt(prompt, reply))
        .await
        .map_err(|_| anyhow::anyhow!("Closed"))?;
    Ok(rx.await?.trim().to_owned())
}

async fn address(tx: &Sender, previous: Option<&Peer>) -> Result<String> {
    let mut initial = previous
        .and_then(|p| p.manual_host.clone())
        .unwrap_or_default();
    let mut message = if previous.is_some() {
        "Enter the tablet’s IP address or hostname. Leave blank for automatic discovery."
    } else {
        "Open PC sync → Pair PC on your reMarkable. Enter the tablet’s Wi-Fi or Tailscale address."
    };
    loop {
        let input = ask(
            tx,
            message,
            Some(initial),
            if previous.is_some() {
                "Save"
            } else {
                "Continue"
            },
        )
        .await?;
        if previous.is_some() && input.is_empty() {
            return Ok(input);
        }
        if store::valid_host(&input) {
            let this_pc = input
                .trim_end_matches('.')
                .eq_ignore_ascii_case("localhost")
                || input.parse::<std::net::IpAddr>().is_ok_and(|ip| {
                    ip.is_loopback()
                        || ip.is_unspecified()
                        || if_addrs::get_if_addrs()
                            .is_ok_and(|list| list.iter().any(|a| a.ip() == ip.to_canonical()))
                });
            if !this_pc {
                return Ok(input);
            }
            message = "That’s this PC. Enter the reMarkable’s Wi-Fi or Tailscale address.";
        } else {
            message = "Enter a tablet IP address or hostname without a port or URL.";
        }
        initial = input;
    }
}

async fn enroll(tx: &Sender, store: &mut Store, host: String) -> Result<usize> {
    let mut stream = transport::open(&store.dir, &host, None, "pair").await?;
    transport::expect(&mut stream, "verify").await?;
    let (pin, code) = transport::comparison(&stream)?;
    let message = format!(
        "Pairing code   {code}\nConfirm only if the same eight digits appear on the tablet."
    );
    tokio::select! {
        biased;
        _=stream.fill_buf()=>bail!("Tablet closed pairing"),
        reply=ask(tx,message,None,"Codes match")=>{reply?;}
    }
    let peer = Peer {
        pin,
        host,
        manual_host: None,
    };
    store.peers.retain(|p| p.pin != peer.pin);
    store.peers.push(peer);
    let next = store.peers.len() - 1;
    let file = store.stage()?;
    transport::control(&mut stream, "confirm").await?;
    transport::expect(&mut stream, "paired").await?;
    store.peers[next].reset()?;
    store.commit(file)?;
    Ok(next)
}

async fn change(
    tx: &Sender,
    store: &mut Store,
    selected: Option<usize>,
    action: Action,
) -> Result<Option<usize>> {
    if matches!(action, Action::Pair) {
        let host = address(tx, None).await?;
        return Ok(Some(
            timeout(Duration::from_secs(120), enroll(tx, store, host)).await??,
        ));
    }
    let i = selected.ok_or_else(|| anyhow::anyhow!("No tablet"))?;
    let peer = &mut store.peers[i];
    if matches!(action, Action::Address) {
        let host = address(tx, Some(peer)).await?;
        peer.manual_host = (!host.is_empty()).then_some(host);
        store.commit(store.stage()?)?;
        return Ok(Some(i));
    }
    ensure!(matches!(action, Action::Unpair));
    ask(
        tx,
        format!("Revoke this PC’s clipboard key on {}?", peer.address()),
        None,
        "Unpair",
    )
    .await?;
    let revoke = async {
        let mut stream = transport::open(&store.dir, peer.address(), Some(peer), "unpair").await?;
        transport::expect(&mut stream, "unpaired").await
    };
    if !matches!(timeout(Duration::from_secs(20), revoke).await, Ok(Ok(()))) {
        ask(tx,"Couldn’t revoke pairing on the tablet. Forget it only on this PC? You’ll also need to remove this PC in PC sync on the tablet.",None,"Forget here").await?;
    }
    peer.reset()?;
    store.peers.remove(i);
    store.commit(store.stage()?)?;
    Ok((!store.peers.is_empty()).then_some(0))
}

pub(super) async fn run(tx: Sender, mut store: Store, selected: Option<usize>, action: Action) {
    let event = match change(&tx, &mut store, selected, action).await {
        Ok(next) => Update::Saved(store, next),
        Err(_) => Update::Failed(match action {
            Action::Pair => {
                "Pairing didn’t finish. Check the address and reopen Pair PC on your tablet."
            }
            Action::Address => "Couldn’t save the tablet address.",
            _ => "Couldn’t remove this tablet.",
        }),
    };
    let _ = tx.send(event).await;
}
