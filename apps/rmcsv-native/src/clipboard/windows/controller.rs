use super::{
    Action, State, formats,
    link::{Delivery, Link, Policy, Update, now},
    store::{self, Peer, Store},
    version,
};
use anyhow::Result;
use serde_json::json;
use std::{collections::HashMap, future::pending};
use tokio::{
    sync::oneshot,
    time::{Duration, Instant, sleep_until},
};

struct Owned {
    id: String,
    sequence: u32,
    expires: u64,
}

pub(super) struct Controller {
    hwnd: isize,
    store: Store,
    state: State,
    policy: Option<Policy>,
    consent: bool,
    pause: Option<bool>,
    auto: Option<bool>,
    asleep: bool,
    link: Option<Link>,
    reply: Option<oneshot::Sender<String>>,
    retry: Option<Instant>,
    backoff: u64,
    connected_since: Option<Instant>,
    feedback: Option<Instant>,
    baseline: u32,
    owned: Option<Owned>,
    seen: HashMap<String, u64>,
    pending: Option<(Instant, Delivery)>,
}

impl Controller {
    pub fn new(hwnd: isize, asleep: bool) -> Result<Self> {
        let store = Store::load()?;
        let selected = store::read("SelectedDevice")
            .and_then(|pin| store.peers.iter().position(|p| p.pin == pin))
            .or_else(|| (!store.peers.is_empty()).then_some(0));
        let mut c = Self {
            hwnd,
            store,
            state: State::default(),
            policy: None,
            consent: false,
            pause: None,
            auto: None,
            asleep,
            link: None,
            reply: None,
            retry: None,
            backoff: 1,
            connected_since: None,
            feedback: None,
            baseline: 0,
            owned: None,
            seen: HashMap::new(),
            pending: None,
        };
        c.select(selected);
        Ok(c)
    }

    fn peer(&self) -> Option<&Peer> {
        self.state.selected.and_then(|i| self.store.peers.get(i))
    }

    fn select(&mut self, i: Option<usize>) {
        self.disconnect();
        self.clear();
        self.seen.clear();
        self.state = State {
            selected: i,
            devices: self
                .store
                .peers
                .iter()
                .enumerate()
                .map(|(i, p)| {
                    if self
                        .store
                        .peers
                        .iter()
                        .any(|other| other.pin != p.pin && other.address() == p.address())
                    {
                        format!("{} · {}", p.address(), i + 1)
                    } else {
                        p.address().to_string()
                    }
                })
                .collect(),
            ..Default::default()
        };
        if let Some(peer) = self.peer().cloned() {
            let _ = store::save("SelectedDevice", &peer.pin);
            self.pause = match peer.get("Pause").as_deref() {
                Some("True") => Some(true),
                Some("False") => Some(false),
                _ => None,
            };
            self.auto = (peer.get("DisableAuto").as_deref() == Some("1")).then_some(false);
            self.consent = self.auto.is_none() && peer.get("Automatic").as_deref() == Some("1");
            self.state.paused = self.pause.unwrap_or(false);
        } else {
            let _ = store::save("SelectedDevice", "");
            self.pause = None;
            self.auto = None;
            self.consent = false;
        }
        self.backoff = 1;
        self.connect();
    }

    pub fn snapshot(&self) -> State {
        let mut s = self.state.clone();
        if s.busy {
            return s;
        }
        s.connected = self.policy.is_some();
        s.can_reconnect = self.retry.is_some();
        s.can_send = self.ready();
        s.automatic = self.auto.unwrap_or_else(|| self.automatic());
        s.ttl = self.policy.map(|p| p.ttl);
        s.status = match self.policy {
            _ if s.selected.is_none() => "No paired reMarkable",
            None if self.link.is_some() => "Connecting to reMarkable…",
            None if s.paused => "Paused · waiting for tablet",
            None => "Waiting for reMarkable",
            Some(_) if self.pause == Some(false) => "Resuming synchronization…",
            Some(_) if self.pause == Some(true) => "Pausing synchronization…",
            Some(_) if s.paused => "Synchronization paused",
            Some(_) if self.auto == Some(true) => "Enabling automatic sync…",
            Some(p) if !p.tablet => "Connected · waiting for tablet",
            Some(_) if s.automatic => "Connected · automatic sync",
            _ => "Connected to reMarkable",
        }
        .into();
        s
    }

    fn ready(&self) -> bool {
        self.policy.is_some_and(|p| !p.paused) && !self.state.paused && self.pause.is_none()
    }
    fn automatic(&self) -> bool {
        self.consent && self.auto.is_none() && self.policy.is_some_and(|p| p.auto)
    }
    pub fn listen(&self) -> bool {
        self.ready() && (self.automatic() || self.owned.is_some())
    }

    fn feedback(&mut self, s: &str) {
        self.state.feedback = s.to_owned();
        self.feedback = (!s.is_empty()).then(|| Instant::now() + Duration::from_secs(10));
    }

    fn disconnect(&mut self) {
        self.link = None;
        self.reply = None;
        self.policy = None;
        self.connected_since = None;
        self.invalidate();
        self.retry = None;
        if self.auto == Some(true) {
            self.auto = None;
        }
        self.state.busy = false;
        self.state.prompt = None;
    }

    fn connect(&mut self) {
        if self.asleep || self.state.selected.is_none() {
            return;
        }
        self.retry = None;
        self.link = Some(Link::start(
            self.store.clone(),
            self.state.selected,
            Action::Reconnect,
            self.hwnd,
        ));
    }

    pub fn sleep(&mut self, asleep: bool) {
        if self.asleep == asleep {
            return;
        }
        self.asleep = asleep;
        self.disconnect();
        if !asleep {
            self.backoff = 1;
            self.connect();
        }
    }

    pub fn answer(&mut self, id: u64, text: String) {
        if self.state.prompt.as_ref().is_some_and(|p| p.id == id)
            && let Some(reply) = self.reply.take()
        {
            self.state.prompt = None;
            self.state.status = "Waiting for reMarkable…".into();
            let _ = reply.send(text);
        }
    }

    fn control(&self, frame: serde_json::Value) {
        if let Some(link) = &self.link {
            link.control(frame);
        }
    }

    fn invalidate(&mut self) {
        if let Some(link) = &self.link {
            link.invalidate();
        }
        self.baseline = version();
        self.feedback("");
        if let Some((_, item)) = self.pending.take() {
            self.discard(item);
        }
    }

    pub fn perform(&mut self, action: Action, sequence: u32) {
        if self.asleep {
            return;
        }
        if self.state.busy {
            if matches!(action, Action::Cancel) {
                self.disconnect();
                self.connect();
            }
            return;
        }
        match action {
            Action::Pair | Action::Address | Action::Unpair => {
                self.disconnect();
                self.state.busy = true;
                self.state.status = "Connecting to reMarkable…".into();
                self.link = Some(Link::start(
                    self.store.clone(),
                    self.state.selected,
                    action,
                    self.hwnd,
                ));
            }
            Action::Select(i) if (i as usize) < self.store.peers.len() => {
                self.select(Some(i as usize))
            }
            Action::Reconnect if self.retry.is_some() => {
                self.feedback("");
                self.backoff = 1;
                self.connect();
            }
            Action::Pause if self.peer().is_some() => {
                let paused = !self.state.paused;
                self.invalidate();
                self.pause = Some(paused);
                self.state.paused = paused;
                if paused {
                    self.clear();
                }
                self.save("Pause", if paused { "True" } else { "False" });
                if self.policy.is_some() {
                    self.control(json!({"op":"settings","paused":paused}));
                }
            }
            Action::Automatic if self.policy.is_some() => {
                let on = !self.auto.unwrap_or_else(|| self.automatic());
                self.invalidate();
                let remote = self.policy.is_some_and(|p| p.auto);
                self.consent = on && remote && self.auto.is_none();
                self.auto = (!self.consent).then_some(on);
                self.save("Automatic", if self.consent { "1" } else { "" });
                self.save("DisableAuto", if on { "" } else { "1" });
                if self.auto.is_some() {
                    self.control(json!({"op":"settings","auto":on}));
                }
            }
            Action::Lifetime(ttl)
                if self.policy.is_some()
                    && matches!(ttl, 15 | 30 | 60 | 120 | 300 | 900 | 3600) =>
            {
                self.control(json!({"op":"settings","ttl":ttl}));
            }
            Action::Send if self.ready() => {
                // A queued clipboard notification must not replace a manual send.
                if sequence == version() {
                    self.baseline = sequence;
                }
                self.send(sequence, true);
            }
            _ => (),
        }
    }

    fn save(&mut self, key: &str, value: &str) {
        if self.peer().is_some_and(|p| p.set(key, value).is_err()) {
            self.feedback("Couldn’t save clipboard preferences.");
        }
    }

    fn policy(&mut self, p: Policy) {
        let changed = self
            .policy
            .is_some_and(|old| p.paused != old.paused || p.auto != old.auto || p.ttl != old.ttl);
        if changed {
            self.invalidate();
        }
        if self.policy.is_none() || changed {
            self.baseline = version();
        }
        self.connected_since.get_or_insert_with(Instant::now);
        self.policy = Some(p);
        if let Some(desired) = self.pause {
            if desired == p.paused {
                self.pause = None;
                self.save("Pause", "");
            } else {
                self.control(json!({"op":"settings","paused":desired}));
            }
        }
        self.state.paused = self.pause.unwrap_or(p.paused);
        if self.state.paused {
            self.clear();
        }
        if let Some(on) = self.auto {
            if on == p.auto {
                self.auto = None;
                self.consent = on;
                self.baseline = version();
                self.save("Automatic", if on { "1" } else { "" });
                self.save("DisableAuto", "");
            } else if !on {
                self.control(json!({"op":"settings","auto":false}));
            }
        }
    }

    fn send(&self, sequence: u32, manual: bool) {
        if let (Some(p), Some(link)) = (self.policy, &self.link) {
            link.send(sequence, manual, p.ttl);
        }
    }

    pub fn changed(&mut self) {
        let current = version();
        if current == 0 {
            return;
        }
        if let Some(old) = &self.owned
            && old.sequence != current
        {
            if self.ready() {
                self.control(json!({"op":"clear","id":old.id}));
            }
            self.owned = None;
        }
        if current == self.baseline {
            return;
        }
        self.baseline = current;
        if self.ready() && self.automatic() {
            self.send(current, false);
        }
    }

    fn clear(&mut self) {
        if let Some(owned) = &mut self.owned {
            if formats::clear(self.hwnd, owned.sequence, &owned.id).is_ok() {
                self.owned = None;
            } else {
                owned.expires = 0;
            }
        }
    }

    fn discard(&mut self, item: Delivery) {
        self.control(json!({"op":"clear","id":item.id}));
        if self.seen.len() < 8192 {
            self.seen.insert(item.id, item.expires);
        }
    }

    fn deliver(&mut self, mut item: Delivery) {
        let time = now();
        self.seen.retain(|_, expires| *expires > time);
        let current = version();
        let ours = self
            .owned
            .as_ref()
            .filter(|o| formats::ours(self.hwnd, o.sequence));
        let allowed = self.ready()
            && (item.manual || self.automatic())
            && self.link.as_ref().is_some_and(|l| l.current(&item));
        if self.seen.contains_key(&item.id) {
            let op = if allowed && ours.is_some_and(|o| o.id == item.id) {
                "ack"
            } else {
                "clear"
            };
            self.control(json!({"op":op,"id":item.id}));
            return;
        }
        if !allowed || self.seen.len() >= 8192 || item.expires <= time {
            self.discard(item);
            return;
        }
        if item.sequence != current && ours.is_none() {
            if item.manual {
                self.feedback("Kept your newer clipboard item.");
            }
            self.discard(item);
            return;
        }
        match item.data.publish(self.hwnd, current) {
            Ok(Some(seq)) if formats::ours(self.hwnd, seq) => {
                self.baseline = seq;
                self.seen.insert(item.id.clone(), item.expires);
                self.control(json!({"op":"ack","id":item.id}));
                self.owned = Some(Owned {
                    id: item.id,
                    sequence: seq,
                    expires: item.expires,
                });
                if item.manual {
                    self.feedback("Copied from reMarkable · Ctrl+V to paste");
                }
            }
            Ok(None) => self.pending = Some((Instant::now() + Duration::from_millis(125), item)),
            _ => {
                self.feedback("Couldn’t update the Windows clipboard.");
                self.discard(item);
            }
        }
    }

    fn update(&mut self, event: Option<Update>) {
        match event {
            Some(Update::State(p)) => self.policy(p),
            Some(Update::Clear) => {
                self.pending = None;
                self.clear();
            }
            Some(Update::Item(item)) => {
                self.pending = None;
                self.deliver(item);
            }
            Some(Update::Feedback(message)) => self.feedback(message),
            Some(Update::Prompt(prompt, reply)) => {
                self.state.prompt = Some(prompt.into());
                self.reply = Some(reply);
            }
            Some(Update::Saved(store, selected)) => {
                self.store = store;
                self.select(selected);
            }
            Some(Update::Failed(message)) => {
                self.disconnect();
                self.connect();
                self.feedback(message);
            }
            None => {
                // A tablet waking up can accept a connection and immediately drop it.
                if self
                    .connected_since
                    .is_some_and(|t| t.elapsed() >= Duration::from_secs(30))
                {
                    self.backoff = 1;
                }
                self.disconnect();
                self.retry = Some(Instant::now() + Duration::from_secs(self.backoff));
                self.backoff = (self.backoff * 2).min(60);
            }
        }
    }

    pub fn tick(&mut self) {
        let time = Instant::now();
        if self.feedback.is_some_and(|t| t <= time) {
            self.feedback("");
        }
        if self.retry.is_some_and(|t| t <= time) {
            self.connect();
        }
        if self.owned.as_ref().is_some_and(|o| o.expires <= now()) {
            self.clear();
        }
        if let Some((_, item)) = self.pending.take_if(|(at, _)| *at <= time) {
            self.deliver(item);
        }
    }

    pub async fn next(&mut self) {
        let expiry = self.owned.as_ref().map(|o| {
            Instant::now()
                + Duration::from_secs(o.expires.saturating_sub(now()))
                    .max(Duration::from_millis(250))
        });
        let retry_write = self.pending.as_ref().map(|(at, _)| *at);
        let deadline = [self.retry, self.feedback, expiry, retry_write]
            .into_iter()
            .flatten()
            .min();
        tokio::select! {
            event=async{match &mut self.link {Some(link)=>link.updates.recv().await,None=>pending().await}}=>self.update(event),
            _=async{match deadline {Some(at)=>sleep_until(at).await,None=>pending().await}}=>(),
        }
    }
}

impl Drop for Controller {
    fn drop(&mut self) {
        self.link = None;
        for delay in [0, 10, 20, 40] {
            if self.owned.is_none() {
                break;
            }
            std::thread::sleep(Duration::from_millis(delay));
            self.clear();
        }
    }
}
