use std::time::{Duration, SystemTime, UNIX_EPOCH};

use anyhow::{Result, bail, ensure};
use bytes::{Buf, BytesMut};
use rand::{RngCore, rngs::OsRng};
use reqwest::{Response, StatusCode, header::CONTENT_TYPE};
use serde::Deserialize;
use serde_json::json;
use sha2::{Digest, Sha256};
use tokio::{
    sync::watch,
    time::{Instant, sleep, sleep_until, timeout, timeout_at},
};
use tokio_util::sync::CancellationToken;
use zeroize::Zeroizing;

use super::{
    Phase, Snapshot,
    display::Decoder,
    peer::{IceServer, Peer},
};
use crate::protocol::Client;

const SIGNALING: &str = "application/vnd.rmcsv.screen-signaling";
const MAX_PACKET: usize = (128 << 10) + 8192;

#[derive(Deserialize)]
#[serde(
    tag = "type",
    rename_all = "lowercase",
    rename_all_fields = "camelCase"
)]
enum Signal {
    Ready {
        peer: String,
        #[serde(default, deserialize_with = "super::peer::decode_ice_servers")]
        ice_servers: Vec<IceServer>,
        #[serde(default)]
        native_relay: bool,
    },
    Offer {
        #[serde(default)]
        description: String,
        #[serde(default)]
        sdp: String,
    },
    Candidate {
        candidate: String,
        mid: Option<String>,
    },
    #[serde(other)]
    Unknown,
}

enum Packet {
    Signal(Signal),
    Display(Zeroizing<Vec<u8>>),
}

struct Signaling<'a> {
    client: &'a Client,
    url: String,
    challenge: [u8; 32],
    sequence: u64,
    response: Response,
    buffer: BytesMut,
    expires: Instant,
}

impl Signaling<'_> {
    // Retain partial prefix/body data across select! calls, including when a
    // pen event arrives on the data channel while the HTTP body is pending.
    async fn packet(&mut self) -> Result<BytesMut> {
        loop {
            if self.buffer.len() >= 4 {
                let len = (&self.buffer[..4]).get_u32() as usize;
                if len == 0 {
                    self.buffer.advance(4);
                    continue;
                }
                ensure!((141..=MAX_PACKET).contains(&len));
                if self.buffer.len() >= len + 4 {
                    self.buffer.advance(4);
                    return Ok(self.buffer.split_to(len));
                }
            }
            let Some(chunk) = self.response.chunk().await? else {
                bail!("Screen stream closed");
            };
            self.buffer.extend_from_slice(&chunk);
        }
    }

    async fn next(&mut self) -> Result<Packet> {
        loop {
            let packet = timeout_at(self.expires, self.packet()).await??;
            let stamp = (&packet[..8]).get_u64();
            let now = SystemTime::now().duration_since(UNIX_EPOCH)?.as_millis() as u64;
            ensure!(stamp > now.saturating_sub(20_000) && stamp <= now + 5_000);
            ensure!((&packet[8..16]).get_u64() == self.client.epoch());
            let mut message = b"rmcsv/v2/screen-frame\0".to_vec();
            message.extend_from_slice(&packet[..16]);
            message.extend_from_slice(&Sha256::digest(&packet[80..]));
            self.client.verify_signature(&packet[16..80], &message)?;
            let body = Zeroizing::new(self.client.open_object("screen-signal", &packet[80..])?);
            ensure!(body.len() >= 40 && body[..32] == self.challenge);
            ensure!((&body[32..40]).get_u64() == self.sequence);
            self.sequence += 1;
            self.expires = Instant::now() + Duration::from_millis(stamp + 20_000 - now);
            match body.get(40) {
                None => continue, // authenticated heartbeat
                Some(0) => {
                    ensure!(body.len() > 41);
                    return Ok(Packet::Display(body));
                }
                Some(_) => return Ok(Packet::Signal(serde_json::from_slice(&body[40..])?)),
            }
        }
    }

    async fn reply(&self, peer: &str, answer: Option<String>) -> Result<()> {
        let viewer = hex::encode(self.challenge);
        let reply = match answer {
            Some(description) => {
                json!({ "viewer": viewer, "peer": peer, "description": description })
            }
            None => json!({ "viewer": viewer, "peer": peer, "mode": "relay" }),
        };
        let plain = Zeroizing::new(serde_json::to_vec(&reply)?);
        ensure!(plain.len() <= 100 << 10);
        let body = self.client.seal_object("screen-answer", &plain)?;
        let res = self
            .client
            .http()
            .post(&self.url)
            .bearer_auth(self.client.read_token())
            .header(CONTENT_TYPE, "application/octet-stream")
            .timeout(Duration::from_secs(5))
            .body(body)
            .send()
            .await?;
        ensure!(res.status().is_success());
        Ok(())
    }
}

struct Viewer {
    updates: watch::Sender<Snapshot>,
    rotation: watch::Receiver<u8>,
    visible: watch::Receiver<bool>,
    was_live: bool,
}

impl Viewer {
    fn status(&self, phase: Phase) {
        self.updates.send_if_modified(|snapshot| {
            if snapshot.phase == phase && snapshot.display.is_none() {
                return false;
            }
            *snapshot = Snapshot {
                phase,
                display: None,
            };
            true
        });
    }

    // Return true when a hidden window needs the next visibility notification.
    fn publish(&mut self, phase: Phase, decoder: &mut Decoder) -> bool {
        if !decoder.has_frame() {
            // A resize invalidates the old page for both display and copying.
            // A split update to the same canvas still has a usable frame.
            self.status(phase);
            return false;
        }
        self.was_live = true;
        let rotation = *self.rotation.borrow_and_update();
        if !*self.visible.borrow_and_update() {
            return true;
        }
        self.updates.send_replace(Snapshot {
            phase,
            display: decoder.display(rotation),
        });
        false
    }

    // Keep checking the tablet's signed heartbeats even on direct WebRTC.
    // Return Ok to try the same session's relay, errors for a fresh challenge.
    async fn receive(
        &mut self,
        session: &mut Signaling<'_>,
        id: &str,
        mut direct: Option<&mut Peer>,
        first_frame: Instant,
        offer_deadline: Option<Instant>,
    ) -> Result<()> {
        let mut decoder = Decoder::default();
        let mut deferred = false;
        let relay = direct.is_none();
        let phase = if relay { Phase::Relay } else { Phase::Direct };
        let mut deadline = Some(offer_deadline.unwrap_or(first_frame));
        loop {
            let buffered = decoder.buffered_bytes();
            let changed = tokio::select! {
                _ = sleep_until(deadline.unwrap_or(first_frame)), if deadline.is_some() => return Ok(()),
                rotate = self.rotation.changed() => { rotate?; true },
                shown = self.visible.changed(), if deferred => { shown?; true },
                data = async { direct.as_deref_mut().unwrap().receive().await }, if !relay => {
                    let Ok(data) = data else { return Ok(()) };
                    match decoder.receive(&data) {
                        Ok(changed) => changed,
                        Err(_) if !self.was_live => return Ok(()),
                        Err(error) => return Err(error),
                    }
                }
                packet = session.next() => {
                    match packet? {
                        Packet::Display(data) => {
                            ensure!(relay);
                            decoder.receive(&data[41..])?
                        }
                        Packet::Signal(signal) => {
                            let Some(peer) = direct.as_deref_mut() else { continue };
                            match signal {
                                Signal::Candidate { candidate, mid } => peer.add_candidate(candidate, mid).await,
                                Signal::Offer { description, sdp } => {
                                    let offer = if description.is_empty() { sdp } else { description };
                                    match timeout_at(first_frame, peer.answer(offer)).await {
                                        Ok(Ok(Some(sdp))) => {
                                            deadline = Some(first_frame);
                                            let posted = timeout_at(first_frame, session.reply(id, Some(sdp))).await;
                                            if !matches!(posted, Ok(Ok(()))) {
                                                return Ok(());
                                            }
                                        }
                                        Ok(Ok(None)) => {}
                                        _ => return Ok(()),
                                    }
                                }
                                Signal::Ready { .. } => bail!("Duplicate Screen Share session"),
                                Signal::Unknown => {}
                            }
                            continue;
                        }
                    }
                }
            };
            // Preserve ordered deltas and signed heartbeats when covered. The
            // first visibility notification publishes all dirty rows together,
            // even when the tablet has since stopped sending pixels.
            if changed {
                deferred = self.publish(phase, &mut decoder);
            }
            // A static page can be quiet indefinitely. A split update or a resize
            // must finish even if the separate signed heartbeat is still healthy.
            if !decoder.awaiting_frame() {
                deadline = None;
            } else if decoder.buffered_bytes() > buffered {
                // Only new frame bytes extend this timer. Cursor and rotation
                // events must not keep an incomplete image alive.
                deadline = Some(Instant::now() + Duration::from_secs(4));
            } else {
                deadline.get_or_insert_with(|| Instant::now() + Duration::from_secs(8));
            }
        }
    }

    async fn connect(
        &mut self,
        client: &Client,
        direct: &mut Option<Peer>,
        recovering: bool,
    ) -> Result<Phase> {
        let mut challenge = [0; 32];
        OsRng.try_fill_bytes(&mut challenge)?;
        let url = format!(
            "{}/screen/live/{}",
            client.vault_url(),
            hex::encode(challenge)
        );
        let request = client.http().get(&url).bearer_auth(client.read_token());
        let response = timeout(Duration::from_secs(15), request.send()).await??;
        match response.status() {
            StatusCode::NO_CONTENT => return Ok(Phase::Waiting),
            StatusCode::UNAUTHORIZED
            | StatusCode::FORBIDDEN
            | StatusCode::NOT_FOUND
            | StatusCode::GONE => {
                return Ok(Phase::Unavailable);
            }
            StatusCode::TOO_MANY_REQUESTS => return Ok(Phase::Busy),
            StatusCode::OK => {}
            _ => bail!("Screen Share unavailable"),
        }
        if response
            .headers()
            .get(CONTENT_TYPE)
            .is_none_or(|h| h != SIGNALING)
        {
            return Ok(Phase::Unavailable);
        }
        // The direct startup budget includes the offer, ICE gathering and answer.
        let direct_deadline = Instant::now() + Duration::from_secs(9);
        let mut session = Signaling {
            client,
            url,
            response,
            challenge,
            sequence: 1,
            buffer: BytesMut::new(),
            expires: direct_deadline,
        };
        self.status(Phase::Direct);
        let Packet::Signal(Signal::Ready {
            peer,
            ice_servers,
            native_relay,
        }) = session.next().await?
        else {
            bail!("Missing Screen Share offer");
        };
        uuid::Uuid::parse_str(&peer)?;
        *direct = timeout_at(direct_deadline, Peer::new(ice_servers))
            .await
            .ok()
            .and_then(Result::ok);
        if let Some(rtc) = direct.as_mut() {
            // The tablet retries its offer request at four seconds. Allow the
            // first retry on startup. An actual offer gets the full ICE budget.
            let wait = Duration::from_secs(if recovering { 2 } else { 5 });
            let offer_deadline = native_relay.then(|| direct_deadline.min(Instant::now() + wait));
            self.receive(
                &mut session,
                &peer,
                Some(rtc),
                direct_deadline,
                offer_deadline,
            )
            .await?;
        }
        if let Some(rtc) = direct.take() {
            rtc.close(false).await;
        }
        if !*self.visible.borrow() {
            return Ok(Phase::Waiting);
        }
        if !native_relay {
            return Ok(if self.was_live {
                Phase::Retrying
            } else {
                Phase::Unavailable
            });
        }
        self.status(Phase::Relay);
        let relay_deadline =
            Instant::now() + Duration::from_secs(if recovering || self.was_live { 8 } else { 20 });
        session.reply(&peer, None).await?;
        self.receive(&mut session, &peer, None, relay_deadline, None)
            .await?;
        Ok(Phase::Retrying)
    }
}

pub async fn run(
    client: Client,
    updates: watch::Sender<Snapshot>,
    rotation: watch::Receiver<u8>,
    cancel: CancellationToken,
) {
    let (_always_visible, visible) = watch::channel(true);
    run_with_visibility(client, updates, rotation, visible, cancel).await;
}

/// Pause discovery while the viewer is covered, without dropping a live share.
pub async fn run_with_visibility(
    client: Client,
    updates: watch::Sender<Snapshot>,
    rotation: watch::Receiver<u8>,
    visible: watch::Receiver<bool>,
    cancel: CancellationToken,
) {
    let mut viewer = Viewer {
        updates,
        rotation,
        visible,
        was_live: false,
    };
    let mut recovering = false;
    loop {
        tokio::select! {
            _ = cancel.cancelled() => break,
            shown = viewer.visible.wait_for(|shown| *shown) => {
                if shown.is_err() { break; }
            }
        }
        let mut direct = None;
        let mut visibility = viewer.visible.clone();
        let latest = viewer.updates.clone();
        let phase = tokio::select! {
            biased;
            _ = cancel.cancelled() => Phase::Waiting,
            // A viewer can disappear while the HTTP request or ICE handshake
            // is pending. Keep a live decoder for deltas only after a frame
            // has actually been published to the window.
            _ = visibility.wait_for(|shown| !*shown && latest.borrow().display.is_none()) => Phase::Waiting,
            result = viewer.connect(&client, &mut direct, recovering) => result.unwrap_or(Phase::Retrying),
        };
        recovering = std::mem::take(&mut viewer.was_live);
        viewer.status(phase);
        if let Some(peer) = direct {
            peer.close(cancel.is_cancelled()).await;
        }
        if !*viewer.visible.borrow() {
            continue;
        }
        let delay_ms = match phase {
            Phase::Waiting => 1200,
            Phase::Unavailable => 15000,
            Phase::Busy => 5000,
            _ if recovering => 750,
            _ => 3500,
        };
        tokio::select! {
            _ = cancel.cancelled() => break,
            changed = viewer.visible.changed() => {
                if changed.is_err() { break; }
            }
            _ = sleep(Duration::from_millis(delay_ms)) => {}
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn resize_retires_the_live_snapshot_until_new_pixels_arrive() -> Result<()> {
        use flate2::{Compression, write::ZlibEncoder};
        use std::io::Write;

        // One black pixel at (0, 0), valid in either orientation.
        let mut z = ZlibEncoder::new(Vec::new(), Compression::fast());
        z.write_all(&[0, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 2, 0, 0])?;
        let payload = z.finish()?;
        let mut frame = vec![0, 0, 1];
        frame.extend_from_slice(&(payload.len() as u32).to_be_bytes());
        frame.extend(payload);
        let size = [104, 0, 0, 0, 2, 0, 1];

        for phase in [Phase::Relay, Phase::Direct] {
            let (updates, latest) = watch::channel(Snapshot::default());
            let (shown, visible) = watch::channel(true);
            let (_turn, rotation) = watch::channel(0);
            let mut viewer = Viewer {
                updates,
                rotation,
                visible,
                was_live: false,
            };
            let mut decoder = Decoder::default();
            decoder.receive(&size)?;
            assert!(decoder.receive(&frame)?);
            assert!(!viewer.publish(phase, &mut decoder));
            assert!(!decoder.receive(&size)?);
            assert!(!decoder.receive(&frame[..3])?);
            assert!(latest.borrow().display.is_some());
            decoder.receive(&frame[3..])?;

            shown.send_replace(false);
            assert!(decoder.receive(&[104, 0, 0, 0, 1, 0, 2])?);
            assert!(!viewer.publish(phase, &mut decoder));
            assert!(latest.borrow().phase == phase);
            assert!(latest.borrow().display.is_none());
            assert!(viewer.was_live && decoder.awaiting_frame());
            assert!(decoder.receive(&frame)?);
            assert!(viewer.publish(phase, &mut decoder));
            assert!(latest.borrow().display.is_none());
            shown.send_replace(true);
            assert!(!viewer.publish(phase, &mut decoder));
            let snapshot = latest.borrow();
            let display = snapshot.display.as_ref().unwrap();
            assert_eq!((display.width, display.height), (1, 2));
        }
        Ok(())
    }

    #[test]
    fn ready_accepts_go_ice_field_casing_and_null_options() -> Result<()> {
        let id = "11111111-2222-4333-8444-555555555555";
        let Signal::Ready {
            peer,
            ice_servers,
            native_relay,
        } = serde_json::from_value(json!({
            "type": "ready", "peer": id, "nativeRelay": true,
            "iceServers": [
                {"URLs": "stun:example.invalid", "username": null, "Credential": null},
                {"uRLs": ["turn:example.invalid"], "Username": "Viewer", "CREDENTIAL": "Test"}
            ]
        }))?
        else {
            panic!("Ready signal lost");
        };
        assert_eq!(peer, id);
        assert!(native_relay);
        assert_eq!(ice_servers.len(), 2);
        assert_eq!(ice_servers[0].urls, ["stun:example.invalid"]);
        assert!(ice_servers[0].username.is_empty() && ice_servers[0].credential.is_empty());
        assert_eq!(ice_servers[1].urls, ["turn:example.invalid"]);
        assert_eq!(ice_servers[1].username, "Viewer");
        assert_eq!(ice_servers[1].credential, "Test");
        Ok(())
    }

    #[test]
    fn malformed_ice_does_not_discard_ready_or_enable_relay() -> Result<()> {
        let id = "11111111-2222-4333-8444-555555555555";
        let Signal::Ready {
            ice_servers,
            native_relay,
            ..
        } = serde_json::from_value(json!({
            "type": "ready", "peer": id,
            "iceServers": [
                null, {}, {"urls": []}, {"urls": [1]}, {"urls": "https://example.invalid"},
                {"urls": "turn:example.invalid", "username": null},
                {"urls": "stun:ignored.invalid", "credential": false},
                {"urls": "stun:example.invalid"}
            ]
        }))?
        else {
            panic!("Ready signal lost");
        };
        assert!(!native_relay);
        assert_eq!(ice_servers.len(), 1);
        assert_eq!(ice_servers[0].urls, ["stun:example.invalid"]);

        for settings in [json!(null), json!({}), json!(false)] {
            let msg: Signal = serde_json::from_value(json!({
                "type": "ready", "peer": id, "nativeRelay": true, "iceServers": settings
            }))?;
            assert!(matches!(
                msg, Signal::Ready { native_relay: true, ice_servers, .. } if ice_servers.is_empty()
            ));
        }
        for invalid in [
            json!({"type": "ready", "iceServers": null, "nativeRelay": true}),
            json!({"type": "ready", "peer": id, "iceServers": null, "nativeRelay": "yes"}),
        ] {
            assert!(serde_json::from_value::<Signal>(invalid).is_err());
        }
        Ok(())
    }
}
