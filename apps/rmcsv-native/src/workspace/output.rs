//! Render and save off the UI thread. A pending save keeps the workspace
//! alive until the user cancels, the write fails, or the rename completes.
mod destination;
#[cfg(target_os = "macos")]
mod macos;

use super::*;
use destination::Destination;
use std::{
    fs::File,
    io::{BufWriter, Write},
    time::{Duration, Instant},
};
use tokio::sync::watch;
use tokio_util::sync::CancellationToken;

// Apply the same rules to the suggested filename and the stems of ZIP entries.
pub(super) fn suggested_name(name: &str) -> String {
    let mut clean = name.trim_matches([' ', '.']).replace(
        |c: char| {
            c.is_control()
                || matches!(c, '/' | '\\' | ':')
                || (cfg!(windows) && matches!(c, '<' | '>' | '"' | '|' | '?' | '*'))
        },
        "-",
    );
    if clean.is_empty() {
        return "Notebook".into();
    }
    if cfg!(windows) {
        // Device names are reserved even when followed by a file extension.
        let stem = clean
            .split('.')
            .next()
            .unwrap_or_default()
            .trim_end()
            .to_ascii_uppercase();
        let port = stem
            .strip_prefix("COM")
            .or_else(|| stem.strip_prefix("LPT"));
        if matches!(
            stem.as_str(),
            "CON" | "PRN" | "AUX" | "NUL" | "CONIN$" | "CONOUT$"
        ) || port.is_some_and(|s| s.chars().count() == 1 && "0123456789¹²³".contains(s))
        {
            clean.insert(0, '_');
        }
    }
    clean
}

pub(super) struct Progress {
    stop: CancellationToken,
    tx: watch::Sender<(usize, usize)>,
}

impl Progress {
    pub fn check(&self) -> Result<()> {
        anyhow::ensure!(!self.stop.is_cancelled(), "Export cancelled");
        Ok(())
    }

    pub fn report(&self) -> impl FnMut(usize, usize) -> Result<()> + '_ {
        let mut last = Instant::now();
        move |current, total| {
            self.check()?;
            if total > 1 && last.elapsed() >= Duration::from_millis(100) {
                self.tx.send_replace((current, total));
                last = Instant::now();
            }
            Ok(())
        }
    }
}

#[derive(Clone, Copy, PartialEq)]
pub(super) enum Completed {
    CopiedPage(usize),
    SavedPdf(u64),
    QueuedPdf(u64),
}

pub(super) enum PendingOutput {
    File(CancellationToken),
    Upload(CancellationToken),
}

impl PendingOutput {
    pub(super) fn cancel(&self) {
        match self {
            Self::File(stop) | Self::Upload(stop) => stop.cancel(),
        }
    }
}

impl Workspace {
    pub(super) fn confirm_output(&mut self, output: Completed, cx: &mut Cx) {
        let timer = cx.spawn(async move |this, cx| {
            cx.background_executor().timer(Duration::from_secs(2)).await;
            let _ = this.update(cx, |s, cx| {
                s.completed = None;
                cx.notify();
            });
        });
        self.completed = Some((output, timer));
        cx.notify();
    }

    /// Dropping a Tokio task doesn't stop work that's already running on a
    /// blocking thread. Stop between pages and coalesce updates to the UI.
    pub(super) fn prepare_export<T: Send + 'static>(
        &mut self,
        render: impl FnOnce(&Progress) -> Result<T> + Send + 'static,
        done: impl FnOnce(&mut Self, T, &mut Cx) + 'static,
        cx: &mut Cx,
    ) {
        let (tx, rx) = watch::channel((0, 0));
        self.task(
            "Preparing…",
            async move {
                let stop = CancellationToken::new();
                let _on_drop = stop.clone().drop_guard();
                tokio::task::spawn_blocking(move || render(&Progress { stop, tx })).await?
            },
            done,
            cx,
        );
        self.watch_progress(rx, cx);
    }

    fn watch_progress(&self, mut rx: watch::Receiver<(usize, usize)>, cx: &mut Cx) {
        let ticket = self.work_id;
        cx.spawn(async move |this, cx| {
            while rx.changed().await.is_ok() {
                let (current, total) = *rx.borrow_and_update();
                let _ = this.update(cx, |s, cx| {
                    if s.work_id == ticket && s.progress.is_some() {
                        s.progress = Some(format!("Preparing {current} of {total}…"));
                        cx.notify();
                    }
                });
            }
        })
        .detach();
    }

    fn begin_output(
        &mut self,
        kind: fn(CancellationToken) -> PendingOutput,
        cx: &mut Cx,
    ) -> Progress {
        self.cancel();
        let stop = CancellationToken::new();
        self.pending_output = Some(kind(stop.clone()));
        self.session.update(cx, |st, cx| st.begin_write(cx));
        let (tx, rx) = watch::channel((0, 0));
        self.watch_progress(rx, cx);
        Progress { stop, tx }
    }

    // Hold Close, Quit and Sign Out through assembly. The session takes over
    // the write before we release this hold, including on a fast connection.
    pub(super) fn prepare_upload<T: Send + 'static>(
        &mut self,
        render: impl FnOnce(&Progress) -> Result<T> + Send + 'static,
        submit: impl FnOnce(&mut Self, T, &mut Cx) -> bool + 'static,
        cx: &mut Cx,
    ) {
        let progress = self.begin_output(PendingOutput::Upload, cx);
        self.progress = Some("Preparing…".into());
        let ticket = self.work_id;
        let session = self.session.clone();
        let state = session.read(cx);
        let worker = state
            .finalizers
            .spawn_blocking_on(move || render(&progress), &state.runtime);
        cx.spawn(async move |this, cx| {
            let result = worker
                .await
                .context("PDF preparation stopped")
                .and_then(|v| v);
            let submitted = this
                .update(cx, |s, cx| {
                    s.pending_output = None;
                    cx.notify();
                    if s.work_id != ticket {
                        return false;
                    }
                    s.progress = None;
                    match result {
                        Ok(value) => submit(s, value, cx),
                        Err(error) => {
                            s.error = Some(error.to_string());
                            false
                        }
                    }
                })
                .unwrap_or(false);
            session.update(cx, |st, cx| st.end_write(submitted, cx));
        })
        .detach();
        cx.notify();
    }

    pub(super) fn save_file(&mut self, name: String, bytes: Vec<u8>, cx: &mut Cx) {
        self.save_export(
            name,
            move |file, _| {
                file.write_all(&bytes)?;
                Ok(Vec::new())
            },
            |_, _, _| {},
            cx,
        );
    }

    /// Choose the target before doing any rendering. The destination stays
    /// untouched until the last cancellable step has succeeded.
    pub(super) fn save_export(
        &mut self,
        name: String,
        render: impl FnOnce(&mut BufWriter<&mut File>, &Progress) -> Result<Vec<String>>
        + Send
        + 'static,
        on_saved: impl FnOnce(&mut Self, Vec<String>, &mut Cx) + 'static,
        cx: &mut Cx,
    ) {
        if self.pending_output.is_some() || self.progress.is_some() {
            self.error = Some("Wait for the current operation to finish.".into());
            cx.notify();
            return;
        }
        let progress = self.begin_output(PendingOutput::File, cx);
        let ticket = self.work_id;
        let generation = self.generation;
        let session = self.session.clone();
        let name = suggested_name(&name);
        #[cfg(target_os = "macos")]
        let selection = macos::choose(&name);
        #[cfg(not(target_os = "macos"))]
        let selection =
            cx.prompt_for_new_path(&dirs::download_dir().unwrap_or_default(), Some(&name));
        cx.spawn(async move |this, cx| {
            let result: Result<Option<Vec<String>>> = async {
                let Some(path) = selection
                    .await
                    .context("Save dialog closed unexpectedly.")??
                else {
                    return Ok(None);
                };
                if progress.stop.is_cancelled() {
                    return Ok(None);
                }
                this.update(cx, |s, cx| {
                    s.progress = Some("Preparing…".into());
                    cx.notify();
                })?;
                let (tracker, runtime) =
                    session.read_with(cx, |s, _| (s.finalizers.clone(), s.runtime.clone()));
                let staged = tracker
                    .spawn_blocking_on(move || stage_file(path, progress, render), &runtime)
                    .await
                    .context("Export stopped")??;
                let current = this.update(cx, |s, cx| {
                    if s.work_id != ticket || s.session.read(cx).generation != generation {
                        return false;
                    }
                    // From here only the atomic rename is left. Hide Cancel.
                    s.progress = None;
                    cx.notify();
                    true
                })?;
                if !current {
                    return Ok(None);
                }
                tracker
                    .spawn_blocking_on(move || staged.destination.commit(staged.temp), &runtime)
                    .await
                    .context("Save stopped")??;
                Ok(Some(staged.warnings))
            }
            .await;
            let saved = matches!(result, Ok(Some(_)));
            let _ = this.update(cx, |s, cx| {
                s.pending_output = None;
                if s.work_id == ticket {
                    s.progress = None;
                    match result {
                        Ok(Some(warnings)) => on_saved(s, warnings, cx),
                        Ok(None) => {}
                        Err(e) => s.error = Some(format!("Could not save the file. {e}")),
                    }
                }
                cx.notify();
            });
            // A canceled operation still has to release a pending close or quit.
            session.update(cx, |st, cx| st.end_write(saved, cx));
        })
        .detach();
    }
}

struct StagedFile {
    temp: tempfile::NamedTempFile,
    destination: Destination,
    warnings: Vec<String>,
}

fn stage_file(
    path: PathBuf,
    progress: Progress,
    render: impl FnOnce(&mut BufWriter<&mut File>, &Progress) -> Result<Vec<String>>,
) -> Result<StagedFile> {
    progress.check()?;
    let destination = Destination::reserve(&path)?;
    let mut temp = destination.stage()?;
    let warnings = {
        let mut writer = BufWriter::with_capacity(128 * 1024, temp.as_file_mut());
        let warnings = render(&mut writer, &progress)?;
        progress.check()?;
        writer.flush()?;
        warnings
    };
    temp.as_file().sync_all()?;
    Ok(StagedFile {
        temp,
        destination,
        warnings,
    })
}
