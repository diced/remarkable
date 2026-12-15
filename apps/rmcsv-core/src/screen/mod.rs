mod display;
mod peer;
mod stream;

pub use display::{Display, Tile};
pub use stream::{run, run_with_visibility};

#[derive(Clone, Copy, Default, PartialEq)]
pub enum Phase {
    #[default]
    Waiting,
    Direct,
    Relay,
    Retrying,
    Unavailable,
    Busy,
}

#[derive(Clone, Default)]
pub struct Snapshot {
    pub phase: Phase,
    pub display: Option<Display>,
}

impl Snapshot {
    pub fn label(&self) -> &'static str {
        match self.phase {
            Phase::Waiting => "Waiting for tablet",
            Phase::Direct if self.display.is_some() => "Live · WebRTC",
            Phase::Relay if self.display.is_some() => "Live · Encrypted relay",
            Phase::Direct => "Connecting to tablet…",
            Phase::Relay => "Connecting through server…",
            Phase::Retrying => "Reconnecting…",
            Phase::Unavailable => "Screen Share unavailable",
            Phase::Busy => "Viewer limit reached",
        }
    }

    pub fn hint(&self) -> &'static str {
        match self.phase {
            Phase::Waiting => "On your reMarkable, open Quick Settings and tap Screen Share.",
            Phase::Unavailable => "Check your sign-in, server version and tablet proxy.",
            Phase::Busy => "Close another viewer. This window will reconnect automatically.",
            _ => self.label(),
        }
    }
}
