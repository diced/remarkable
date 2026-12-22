//! One timer and one indexer per signed-in session, shared by every window.
use super::{
    Session,
    power::{Monitor, Source},
};
use crate::handwriting;
use gpui::{Context, EventEmitter, Task, ThermalState, WindowId};
use serde::{Deserialize, Serialize};
use std::collections::HashSet;
use std::time::{Duration, Instant};
use tokio::sync::watch;
use tokio_util::task::AbortOnDropHandle;

#[derive(Default, Clone, Copy, PartialEq, Serialize, Deserialize)]
pub enum Schedule {
    #[default]
    Manual,
    Hourly,
    SixHours,
    Daily,
}

impl Schedule {
    fn interval(self) -> Option<Duration> {
        let hours = match self {
            Self::Manual => return None,
            Self::Hourly => 1,
            Self::SixHours => 6,
            Self::Daily => 24,
        };
        Some(Duration::from_secs(3600 * hours))
    }
}

pub enum IndexingChanged {
    Changed,
    Finished,
}
impl EventEmitter<IndexingChanged> for Session {}

#[derive(Default)]
pub(super) struct Environment {
    pub(super) visible: HashSet<WindowId>,
    pub(super) sleeping: bool,
}

struct Run {
    _task: Task<()>,
    automatic: bool,
    progress: Option<(usize, usize)>,
    slow: watch::Sender<bool>,
}

#[derive(Default)]
pub struct Indexing {
    timer: Option<Task<()>>,
    worker: Option<Run>,
    monitor: Option<Monitor>,
    last: Option<Instant>,
    complete: Option<u64>,
    status: Option<String>,
    paused: Option<&'static str>,
}

impl Indexing {
    pub fn running(&self) -> bool {
        self.worker.is_some()
    }

    pub fn progress(&self) -> Option<(usize, usize)> {
        self.worker.as_ref()?.progress
    }

    fn manual_run(&self) -> bool {
        self.worker.as_ref().is_some_and(|run| !run.automatic)
    }

    pub fn label(&self, hint: &str) -> String {
        if let Some(reason) = self.paused {
            return reason.into();
        }
        let status = self.status.as_deref().unwrap_or(hint);
        if self.worker.as_ref().is_some_and(|run| *run.slow.borrow()) {
            format!("{status} · Reduced speed")
        } else {
            status.into()
        }
    }

    pub(super) fn cleared(&mut self) {
        self.suspend();
        self.complete = None;
        // Keep the user's schedule without immediately rebuilding what they cleared.
        self.last = Some(Instant::now());
        self.status = Some("Index cleared".into());
    }

    pub(super) fn invalidate(&mut self) {
        self.complete = None;
        if !self.running() {
            self.status = None;
        }
    }

    fn pause(&mut self, reason: Option<&'static str>) {
        self.timer = None;
        if self.worker.take().is_some() {
            self.status = None;
        }
        self.paused = reason;
    }

    pub(super) fn suspend(&mut self) {
        self.pause(None);
        self.monitor = None;
    }
}

#[derive(PartialEq)]
enum Trigger {
    Reconcile,
    Due,
    Manual,
}

fn pause_reason(
    source: Source,
    thermal: ThermalState,
    allow_battery: bool,
) -> Option<&'static str> {
    if matches!(thermal, ThermalState::Serious | ThermalState::Critical) {
        return Some("Paused while your computer cools down");
    }
    match source {
        Source::Saver => Some("Paused for power saving"),
        Source::Unknown if !allow_battery => Some("Waiting for power source information"),
        Source::Battery if !allow_battery => Some("Waiting for external power"),
        _ => None,
    }
}

impl Session {
    pub(super) fn observe_index_environment(cx: &mut Context<Self>) {
        let owner = cx.weak_entity();
        cx.on_system_sleep(move |cx| {
            let _ = owner.update(cx, |s, cx| {
                s.index_environment.sleeping = true;
                cx.notify();
                s.indexing.suspend();
                cx.emit(IndexingChanged::Changed);
            });
        })
        .detach();
        let owner = cx.weak_entity();
        cx.on_system_wake(move |cx| {
            let _ = owner.update(cx, |s, cx| {
                s.index_environment.sleeping = false;
                cx.notify();
                s.schedule_index(cx);
            });
        })
        .detach();
        let owner = cx.weak_entity();
        cx.on_thermal_state_change(move |cx| {
            let _ = owner.update(cx, |s, cx| s.index_power_changed(cx));
        })
        .detach();
    }

    pub fn index_window_visibility(&mut self, id: WindowId, visible: bool, cx: &mut Context<Self>) {
        let windows = &mut self.index_environment.visible;
        let hidden = windows.is_empty();
        if visible {
            windows.insert(id);
        } else {
            windows.remove(&id);
        }
        if hidden != windows.is_empty() {
            self.index_power_changed(cx);
        }
    }

    pub(super) fn index_power_changed(&mut self, cx: &mut Context<Self>) {
        if self.indexing.monitor.is_some() {
            self.update_index(Trigger::Reconcile, cx);
        }
    }

    pub fn set_index_schedule(&mut self, schedule: Schedule, cx: &mut Context<Self>) {
        if self.prefs.index_schedule != schedule {
            self.prefs.index_schedule = schedule;
            self.save_settings(cx);
            self.indexing.timer = None;
            self.update_index(Trigger::Reconcile, cx);
        }
    }

    pub fn syncs_handwriting(&self) -> bool {
        self.client
            .as_ref()
            .is_some_and(|client| self.prefs.ink_sync_vault.as_deref() == Some(client.vault_id()))
    }

    pub fn handwriting_target(&self, item: &crate::protocol::Document) -> handwriting::Target {
        self.open_books.target(self.generation, item)
    }

    pub fn toggle_handwriting_sync(&mut self, cx: &mut Context<Self>) {
        if self.storage.clearing.is_some() || self.storage.removing_shared {
            return;
        }
        let Some(client) = &self.client else { return };
        let enable = !self.syncs_handwriting();
        self.prefs.ink_sync_vault = enable.then(|| client.vault_id().to_owned());
        self.ink.share(enable);
        self.save_settings(cx);
        self.indexing.suspend();
        self.indexing.invalidate();
        if enable && self.library().is_some_and(|l| !l.offline) {
            self.begin_index(false, false, true, cx);
        } else {
            self.indexing.status = enable.then(|| "Offline · Sync on the next index pass".into());
            self.schedule_index(cx);
        }
        cx.emit(IndexingChanged::Changed);
        cx.notify();
    }

    pub fn toggle_index_on_battery(&mut self, cx: &mut Context<Self>) {
        self.prefs.index_on_battery = !self.prefs.index_on_battery;
        self.save_settings(cx);
        self.update_index(Trigger::Reconcile, cx);
    }

    pub fn stop_index(&mut self, cx: &mut Context<Self>) {
        self.indexing.suspend();
        self.indexing.status = Some("Stopped".into());
        self.indexing.last = Some(Instant::now());
        self.schedule_index(cx);
        cx.emit(IndexingChanged::Finished);
    }

    pub fn start_index(&mut self, cx: &mut Context<Self>) {
        if !self.indexing.running() {
            self.update_index(Trigger::Manual, cx);
        }
    }

    fn pending_interval(&self) -> Option<Duration> {
        if self.indexing.complete == Some(self.revision) || self.library()?.offline {
            return None;
        }
        self.prefs.index_schedule.interval()
    }

    pub(super) fn schedule_index(&mut self, cx: &mut Context<Self>) {
        // Keep the listener only while a pass is pending, paused or running.
        // An identical catalog refresh needs no power read or redraw.
        if !self.indexing.manual_run()
            && self.pending_interval().is_some() != self.indexing.monitor.is_some()
        {
            self.update_index(Trigger::Reconcile, cx);
        }
    }

    fn update_index(&mut self, trigger: Trigger, cx: &mut Context<Self>) {
        cx.emit(IndexingChanged::Changed);
        let manual = trigger == Trigger::Manual || self.indexing.manual_run();
        let interval = self.pending_interval();
        if self.standby
            || self.storage.clearing.is_some()
            || self.storage.removing_shared
            || self.index_environment.sleeping
            || self.client.is_none()
            || self.library().is_none()
            || (!manual && interval.is_none())
        {
            self.indexing.suspend();
            return;
        }

        let source = self
            .indexing
            .monitor
            .get_or_insert_with(|| Monitor::new(cx))
            .source();
        let thermal = cx.thermal_state();
        if !manual && let Some(reason) = pause_reason(source, thermal, self.prefs.index_on_battery)
        {
            // Keep only the listener. An interrupted pass doesn't count
            // towards the interval or change the completed revision.
            self.indexing.pause(Some(reason));
            return;
        }
        self.indexing.paused = None;
        let slow = source != Source::External
            || self.index_environment.visible.is_empty()
            || !matches!(thermal, ThermalState::Nominal);
        if let Some(run) = &self.indexing.worker {
            run.slow
                .send_if_modified(|pace| std::mem::replace(pace, slow) != slow);
            return;
        }
        let busy = self.status.is_some() || self.saving() || self.offline.downloading().is_some();
        if manual || trigger == Trigger::Due && !busy {
            self.begin_index(!manual, slow, false, cx);
        } else if self.indexing.timer.is_none()
            && let Some(interval) = interval
        {
            self.arm_index(interval, cx);
        }
    }

    fn arm_index(&mut self, interval: Duration, cx: &mut Context<Self>) {
        let wait = self
            .indexing
            .last
            .map(|last| interval.saturating_sub(last.elapsed()))
            .unwrap_or_default()
            .max(Duration::from_secs(30));
        let delay = AbortOnDropHandle::new(self.runtime.spawn(async move {
            tokio::time::sleep(wait).await;
        }));
        self.indexing.timer = Some(cx.spawn(async move |owner, cx| {
            if delay.await.is_ok() {
                let _ = owner.update(cx, |session, cx| {
                    session.indexing.timer = None;
                    session.update_index(Trigger::Due, cx);
                });
            }
        }));
    }

    fn begin_index(
        &mut self,
        automatic: bool,
        slow: bool,
        sync_only: bool,
        cx: &mut Context<Self>,
    ) {
        let Some(client) = self.client.clone() else {
            return;
        };
        let Some(library) = self.library() else {
            return;
        };
        let mut docs: Vec<_> = library
            .docs
            .iter()
            .filter(|d| handwriting::searchable(d))
            .collect();
        docs.sort_unstable_by_key(|d| std::cmp::Reverse(d.modified));
        let total = docs.len();
        let targets = docs
            .into_iter()
            .map(|doc| self.handwriting_target(doc))
            .collect();
        let revision = self.revision;
        self.indexing.timer = None;
        let action = if sync_only { "Syncing" } else { "Indexing" };
        self.indexing.status = Some(
            if sync_only {
                "Syncing handwriting…"
            } else {
                "Checking handwriting…"
            }
            .into(),
        );
        let (tx, mut progress) = watch::channel(0);
        let (slow, pace) = watch::channel(slow);
        let generation = client.handwriting_generation();
        let worker = AbortOnDropHandle::new(self.runtime.spawn(handwriting::refresh(
            client,
            self.ink.clone(),
            targets,
            tx,
            pace,
            generation,
            sync_only,
        )));
        let task = cx.spawn(async move |owner, cx| {
            while progress.changed().await.is_ok() {
                let n = *progress.borrow_and_update();
                if owner
                    .update(cx, |s, cx| {
                        if let Some(run) = &mut s.indexing.worker {
                            run.progress = Some((n, total));
                        }
                        s.indexing.status = Some(format!("{action} document {n} of {total}"));
                        cx.emit(IndexingChanged::Changed);
                    })
                    .is_err()
                {
                    return;
                }
                cx.background_executor()
                    .timer(Duration::from_millis(450))
                    .await;
            }
            let outcome = worker.await;
            let _ = owner.update(cx, |s, cx| {
                s.indexing.worker = None;
                if !sync_only {
                    s.indexing.last = Some(Instant::now());
                    s.indexing.complete = outcome
                        .as_ref()
                        .is_ok_and(|v| v.missed == 0 && !v.sync_failed)
                        .then_some(revision);
                }
                s.indexing.status = Some(match outcome {
                    Ok(v) if v.sync_failed => "Sync incomplete · Try Index now".into(),
                    Ok(v) if v.missed > 0 && sync_only => "Some results couldn’t sync".into(),
                    Ok(v) if v.missed > 0 => "Some pages couldn’t be indexed".into(),
                    Ok(_) if total == 0 => "No synced documents yet".into(),
                    Ok(_) if s.revision != revision => "New changes available".into(),
                    Ok(v) if v.transferred > 0 => format!(
                        "Synced {} {}",
                        v.transferred,
                        if v.transferred == 1 {
                            "document"
                        } else {
                            "documents"
                        }
                    ),
                    Ok(_) if sync_only => "Saved results up to date".into(),
                    Ok(v) if v.skipped => "Indexed supported pages".into(),
                    Ok(_) => "Index up to date".into(),
                    Err(_) => "Indexing interrupted".into(),
                });
                s.indexing.monitor = None;
                s.schedule_index(cx);
                cx.emit(IndexingChanged::Finished);
            });
        });
        self.indexing.worker = Some(Run {
            _task: task,
            progress: None,
            automatic,
            slow,
        });
    }
}
