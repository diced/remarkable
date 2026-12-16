//! One cancellable connection. Keep one pending clipboard sequence number,
//! never a queue of past copies. The socket is silent between changes.
use super::{
    Action, Prompt,
    formats::{self, MAX_BYTES, Prepared},
    pairing,
    store::Store,
    transport, version,
};
use anyhow::{Result, ensure};
use base64::{Engine, engine::general_purpose::STANDARD};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use std::{
    sync::{
        Arc,
        atomic::{AtomicU64, Ordering},
    },
    time::{Duration, SystemTime, UNIX_EPOCH},
};
use tokio::{
    io::{AsyncBufReadExt, BufReader},
    sync::{mpsc, oneshot, watch},
    time::timeout,
};
use tokio_util::task::AbortOnDropHandle;
use uuid::Uuid;

const MAX_FRAME: usize = MAX_BYTES.div_ceil(3) * 4 + 2048;
pub(super) fn now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs()
}

#[derive(Deserialize, Clone, Copy, PartialEq)]
pub(super) struct Policy {
    pub paired: bool,
    pub paused: bool,
    pub auto: bool,
    pub tablet: bool,
    pub ttl: u32,
}

#[derive(Deserialize)]
#[serde(tag = "op", rename_all = "lowercase")]
enum Frame {
    State(Policy),
    Clear,
    Item(Item),
}

#[derive(Serialize, Deserialize)]
struct Item {
    id: String,
    kind: String,
    hash: String,
    expires: u64,
    #[serde(default)]
    manual: bool,
    data: String,
}

fn digest(kind: &str, bytes: &[u8]) -> String {
    let hash = Sha256::new()
        .chain_update(kind)
        .chain_update([0])
        .chain_update(bytes)
        .finalize();
    format!("{hash:x}")
}

pub(super) struct Delivery {
    pub id: String,
    pub manual: bool,
    pub expires: u64,
    pub sequence: u32,
    pub generation: u64,
    pub data: Prepared,
}

pub(super) enum Update {
    State(Policy),
    Clear,
    Item(Delivery),
    Feedback(&'static str),
    Prompt(Prompt, oneshot::Sender<String>),
    Saved(Store, Option<usize>),
    Failed(&'static str),
}

fn prepare(raw: Vec<u8>, sequence: u32, generation: u64) -> Result<Option<Update>> {
    let frame: Frame = serde_json::from_slice(&raw)?;
    drop(raw);
    let update = match frame {
        Frame::State(policy) => {
            ensure!(policy.paired && (15..=3600).contains(&policy.ttl));
            Update::State(policy)
        }
        Frame::Clear => Update::Clear,
        Frame::Item(item) => {
            let now = now();
            if item.expires <= now {
                return Ok(None);
            }
            ensure!(
                item.expires <= now + 3600 && Uuid::parse_str(&item.id)?.to_string() == item.id
            );
            let bytes = STANDARD.decode(item.data)?;
            ensure!(
                (1..=MAX_BYTES).contains(&bytes.len()) && digest(&item.kind, &bytes) == item.hash
            );
            let Ok(data) = Prepared::new(&item.id, &item.kind, bytes) else {
                return Ok(Some(Update::Feedback(
                    "Couldn’t prepare the tablet clipboard.",
                )));
            };
            Update::Item(Delivery {
                id: item.id,
                manual: item.manual,
                expires: item.expires,
                sequence,
                generation,
                data,
            })
        }
    };
    Ok(Some(update))
}

#[derive(Clone, Copy)]
struct Upload {
    sequence: u32,
    manual: bool,
    ttl: u32,
    generation: u64,
}

pub(super) struct Link {
    pub updates: mpsc::Receiver<Update>,
    _task: AbortOnDropHandle<()>,
    controls: mpsc::Sender<serde_json::Value>,
    uploads: watch::Sender<Option<Upload>>,
    generation: Arc<AtomicU64>,
}

impl Drop for Link {
    fn drop(&mut self) {
        self.invalidate();
    }
}

impl Link {
    pub fn start(store: Store, index: Option<usize>, action: Action, hwnd: isize) -> Self {
        let (tx, updates) = mpsc::channel(1);
        let (controls, commands) = mpsc::channel(16);
        let (uploads, copies) = watch::channel::<Option<Upload>>(None);
        let generation = Arc::new(AtomicU64::new(0));
        let epoch = generation.clone();
        let task = tokio::spawn(async move {
            if !matches!(action, Action::Reconnect) {
                pairing::run(tx, store, index, action).await;
                return;
            }
            let Some(peer) = index.and_then(|i| store.peers.get(i)) else {
                return;
            };
            let Ok(stream) = transport::open(&store.dir, peer.address(), Some(peer), "sync").await
            else {
                return;
            };
            let (r, w) = tokio::io::split(stream.into_inner());
            tokio::select! {
                _ = receive(BufReader::new(r), &tx, &epoch) => (),
                _ = transmit(w, hwnd, commands, copies, &tx, &epoch) => (),
            }
        });
        Self {
            updates,
            _task: AbortOnDropHandle::new(task),
            controls,
            uploads,
            generation,
        }
    }

    pub fn invalidate(&self) {
        self.generation.fetch_add(1, Ordering::AcqRel);
        self.uploads.send_replace(None);
    }
    pub fn current(&self, delivery: &Delivery) -> bool {
        delivery.generation == self.generation.load(Ordering::Acquire)
    }
    pub fn control(&self, command: serde_json::Value) {
        // Never silently lose a policy change behind stalled writes.
        if self.controls.try_send(command).is_err() {
            self._task.abort();
        }
    }
    pub fn send(&self, sequence: u32, manual: bool, ttl: u32) {
        self.uploads.send_replace(Some(Upload {
            sequence,
            manual,
            ttl,
            generation: self.generation.load(Ordering::Acquire),
        }));
    }
}

async fn receive(
    mut r: impl tokio::io::AsyncBufRead + Unpin,
    tx: &mpsc::Sender<Update>,
    epoch: &AtomicU64,
) -> Result<()> {
    let first = timeout(Duration::from_secs(10), transport::line(&mut r, 1024)).await??;
    let Some(Update::State(policy)) = prepare(first, 0, 0)? else {
        anyhow::bail!("Missing policy")
    };
    if tx.send(Update::State(policy)).await.is_err() {
        return Ok(());
    }
    while !r.fill_buf().await?.is_empty() {
        let start = version();
        let generation = epoch.load(Ordering::Acquire);
        let raw = timeout(Duration::from_secs(30), transport::line(&mut r, MAX_FRAME)).await??;
        let update = if raw.len() > 4096 {
            tokio::task::spawn_blocking(move || prepare(raw, start, generation)).await??
        } else {
            prepare(raw, start, generation)?
        };
        if let Some(event) = update
            && tx.send(event).await.is_err()
        {
            break;
        }
    }
    Ok(())
}

async fn transmit(
    mut w: impl tokio::io::AsyncWrite + Unpin,
    hwnd: isize,
    mut commands: mpsc::Receiver<serde_json::Value>,
    mut copies: watch::Receiver<Option<Upload>>,
    tx: &mpsc::Sender<Update>,
    epoch: &Arc<AtomicU64>,
) -> Result<()> {
    let mut last: Option<(String, u64)> = None;
    let deadline = Duration::from_secs(30);
    loop {
        tokio::select! {
            biased;
            command = commands.recv() => {
                let Some(command) = command else {return Ok(())};
                timeout(deadline, transport::write(&mut w, &serde_json::to_vec(&command)?)).await??;
                continue;
            }
            changed = copies.changed()=>changed?,
        }
        let Some(req) = *copies.borrow_and_update() else {
            last = None;
            continue;
        };
        let guard = epoch.clone();
        let prepared = tokio::task::spawn_blocking(move || encode(hwnd, req, &guard)).await?;
        if epoch.load(Ordering::Acquire) != req.generation {
            continue;
        }
        let message = match prepared {
            Err(_) => "No shareable item. Try copying it again.",
            Ok(packet) if packet.sequence != version() || packet.expires <= now() => {
                "Clipboard changed before sending."
            }
            Ok(packet) => {
                if !req.manual
                    && last
                        .as_ref()
                        .is_some_and(|(hash, end)| *hash == packet.hash && *end > now())
                {
                    continue;
                }
                timeout(deadline, transport::write(&mut w, &packet.bytes)).await??;
                last = Some((packet.hash, packet.expires));
                "Sent to reMarkable"
            }
        };
        if req.manual && tx.send(Update::Feedback(message)).await.is_err() {
            return Ok(());
        }
    }
}

struct Packet {
    hash: String,
    expires: u64,
    sequence: u32,
    bytes: Vec<u8>,
}

fn encode(hwnd: isize, request: Upload, epoch: &AtomicU64) -> Result<Packet> {
    let mut delay = 15;
    let (seq, source) = loop {
        ensure!(epoch.load(Ordering::Acquire) == request.generation);
        match formats::capture(hwnd, request.sequence) {
            Ok(Some(item)) => break item,
            Err(_) if delay <= 240 => {
                std::thread::sleep(Duration::from_millis(delay));
                delay *= 2;
            }
            _ => anyhow::bail!("Clipboard unavailable"),
        }
    };
    let (kind, bytes) = source.encode()?;
    let item = Item {
        id: Uuid::new_v4().to_string(),
        kind: kind.to_owned(),
        hash: digest(kind, &bytes),
        expires: now() + u64::from(request.ttl),
        manual: request.manual,
        data: STANDARD.encode(bytes),
    };
    #[derive(Serialize)]
    struct Out<'a> {
        op: &'a str,
        #[serde(flatten)]
        item: &'a Item,
    }
    let raw = serde_json::to_vec(&Out {
        op: "item",
        item: &item,
    })?;
    Ok(Packet {
        hash: item.hash,
        expires: item.expires,
        sequence: seq,
        bytes: raw,
    })
}
