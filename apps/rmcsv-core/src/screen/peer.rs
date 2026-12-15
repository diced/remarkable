use std::{
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    },
    time::Duration,
};

use anyhow::{Result, bail, ensure};
use bytes::BytesMut;
use rtc::peer_connection::configuration::setting_engine::SctpMaxMessageSize;
use serde::{Deserialize, Deserializer, de::value::MapDeserializer};
use serde_json::Value;
use tokio::{
    sync::{Notify, mpsc, watch},
    time::{Instant, sleep_until, timeout},
};
pub(super) use webrtc::peer_connection::RTCIceServer as IceServer;
use webrtc::{
    data_channel::{DataChannel, DataChannelEvent},
    peer_connection::{
        PeerConnection, PeerConnectionBuilder, PeerConnectionEventHandler, RTCConfigurationBuilder,
        RTCIceCandidateInit, RTCIceGatheringState, RTCPeerConnectionState, RTCSessionDescription,
        SettingEngineBuilder,
    },
};

#[derive(Deserialize)]
#[serde(untagged)]
enum Urls {
    One(String),
    Many(Vec<String>),
}

#[derive(Deserialize)]
struct IceDetails {
    urls: Urls,
    username: Option<String>,
    credential: Option<String>,
}

// Go validates fields case-insensitively, accepts null optional strings and
// forwards the original JSON. Discard unusable entries individually so they
// cannot prevent the signed ready message from negotiating a relay.
pub(super) fn decode_ice_servers<'de, D: Deserializer<'de>>(
    deserializer: D,
) -> Result<Vec<IceServer>, D::Error> {
    let Value::Array(entries) = Value::deserialize(deserializer)? else {
        return Ok(Vec::new());
    };
    Ok(entries
        .into_iter()
        .filter_map(|entry| {
            let Value::Object(fields) = entry else {
                return None;
            };
            let fields = fields.into_iter().map(|(mut key, value)| {
                key.make_ascii_lowercase();
                (key, value)
            });
            let map = MapDeserializer::<_, serde_json::Error>::new(fields);
            let details = IceDetails::deserialize(map).ok()?;
            let server = IceServer {
                urls: match details.urls {
                    Urls::One(url) => vec![url],
                    Urls::Many(urls) => urls,
                },
                username: details.username.unwrap_or_default(),
                credential: details.credential.unwrap_or_default(),
            };
            server
                .urls()
                .is_ok_and(|urls| !urls.is_empty())
                .then_some(server)
        })
        .collect())
}

enum Event {
    Opened(Arc<dyn DataChannel>),
    Message(BytesMut),
    Closed,
}

struct Handler {
    gathered: Arc<Notify>,
    state: watch::Sender<RTCPeerConnectionState>,
    events: mpsc::Sender<Event>,
    attached: AtomicBool,
}

#[async_trait::async_trait]
impl PeerConnectionEventHandler for Handler {
    async fn on_ice_gathering_state_change(&self, state: RTCIceGatheringState) {
        if state == RTCIceGatheringState::Complete {
            self.gathered.notify_one();
        }
    }

    async fn on_connection_state_change(&self, state: RTCPeerConnectionState) {
        // Never let queued pen or pixel updates drop a disconnect or recovery.
        self.state.send_replace(state);
    }

    async fn on_data_channel(&self, channel: Arc<dyn DataChannel>) {
        if self.attached.swap(true, Ordering::Relaxed) {
            tokio::spawn(async move {
                let _ = channel.close().await;
            });
            return;
        }
        let events = self.events.clone();
        // The driver cannot deliver OnOpen until the handler returns.
        tokio::spawn(async move {
            while let Some(event) = channel.poll().await {
                let next = match event {
                    DataChannelEvent::OnOpen => {
                        if channel
                            .send(BytesMut::from(&b"reMarkable\0\0"[..]))
                            .await
                            .is_err()
                        {
                            break;
                        }
                        Event::Opened(channel.clone())
                    }
                    DataChannelEvent::OnMessage(msg) if !msg.is_string => Event::Message(msg.data),
                    DataChannelEvent::OnBufferedAmountLow
                    | DataChannelEvent::OnBufferedAmountHigh => continue,
                    _ => break,
                };
                if events.send(next).await.is_err() {
                    return;
                }
            }
            let _ = events.send(Event::Closed).await;
        });
    }
}

pub(super) struct Peer {
    pc: Box<dyn PeerConnection>,
    gathered: Arc<Notify>,
    pending: Vec<RTCIceCandidateInit>,
    answered: bool,
    state: watch::Receiver<RTCPeerConnectionState>,
    events: mpsc::Receiver<Event>,
    channel: Option<Arc<dyn DataChannel>>,
    disconnected: Option<Instant>,
}

impl Peer {
    pub async fn new(servers: Vec<IceServer>) -> Result<Self> {
        let config = RTCConfigurationBuilder::new()
            .with_ice_servers(servers)
            .build();
        let settings = SettingEngineBuilder::new()
            .with_sctp_max_message_size(SctpMaxMessageSize::Unbounded)
            .with_sctp_max_receive_buffer_size(4 << 20)
            .build();
        let gathered = Arc::new(Notify::new());
        let (tx, events) = mpsc::channel(32);
        let (status, state) = watch::channel(RTCPeerConnectionState::New);
        let pc = PeerConnectionBuilder::new()
            .with_handler(Arc::new(Handler {
                gathered: gathered.clone(),
                state: status,
                events: tx,
                attached: AtomicBool::new(false),
            }))
            .with_configuration(config)
            .with_setting_engine(settings)
            .with_udp_addrs(vec!["0.0.0.0:0", "[::]:0"])
            .build()
            .await?;
        Ok(Self {
            pc: Box::new(pc),
            gathered,
            pending: Vec::new(),
            answered: false,
            state,
            events,
            channel: None,
            disconnected: None,
        })
    }

    pub async fn add_candidate(&mut self, candidate: String, mid: Option<String>) {
        if candidate.is_empty() {
            return;
        }
        let candidate = RTCIceCandidateInit {
            candidate,
            sdp_mid: Some(
                mid.filter(|id| !id.is_empty())
                    .unwrap_or_else(|| "0".into()),
            ),
            ..Default::default()
        };
        if self.answered {
            let _ = self.pc.add_ice_candidate(candidate).await;
        } else if self.pending.len() < 128 {
            self.pending.push(candidate);
        }
    }

    pub async fn answer(&mut self, sdp: String) -> Result<Option<String>> {
        if self.answered {
            return Ok(None);
        }
        self.pc
            .set_remote_description(RTCSessionDescription::offer(sdp)?)
            .await?;
        for candidate in self.pending.drain(..) {
            let _ = self.pc.add_ice_candidate(candidate).await;
        }
        self.pc
            .set_local_description(self.pc.create_answer(None).await?)
            .await?;
        // The tablet accepts a single complete answer instead of trickled viewer ICE.
        let _ = timeout(Duration::from_secs(5), self.gathered.notified()).await;
        let local = self.pc.local_description().await;
        let sdp = local.map(|value| value.sdp).unwrap_or_default();
        ensure!(!sdp.is_empty() && sdp.len() <= 96 << 10);
        self.answered = true;
        Ok(Some(sdp))
    }

    pub async fn receive(&mut self) -> Result<BytesMut> {
        use RTCPeerConnectionState::*;
        loop {
            let event = tokio::select! {
                biased;
                changed = self.state.changed() => {
                    changed?;
                    match *self.state.borrow_and_update() {
                        Failed | Closed => bail!("Screen connection ended"),
                        Disconnected => {
                            self.disconnected.get_or_insert_with(|| Instant::now() + Duration::from_secs(4));
                        }
                        _ => self.disconnected = None,
                    }
                    continue;
                }
                _ = sleep_until(self.disconnected.unwrap_or_else(Instant::now)), if self.disconnected.is_some() => None,
                event = self.events.recv() => event,
            };
            match event {
                Some(Event::Opened(dc)) => self.channel = Some(dc),
                Some(Event::Message(data)) => return Ok(data),
                Some(Event::Closed) | None => bail!("Screen connection ended"),
            }
        }
    }

    pub async fn close(mut self, shutdown: bool) {
        self.events.close();
        if shutdown && let Some(dc) = self.channel.take() {
            let _ = dc.send(BytesMut::from(&[0, 0, 0, 101][..])).await;
        }
        let _ = self.pc.close().await;
    }
}
