use super::*;
use crate::protocol::{Change, MAX_UPLOAD, UnconfirmedChange};
use anyhow::ensure;
use std::{
    path::Path,
    sync::atomic::{AtomicUsize, Ordering},
};

pub type Submission = (Change, Option<Vec<u8>>);

impl Session {
    pub fn check_capacity(&self, total: usize) -> Result<()> {
        let library = self.library().context("Open the library first.")?;
        let room = library.remaining_changes();
        ensure!(
            total <= room,
            "{}",
            match room {
                0 => "The change queue is full. Wait for the tablet to sync.".to_owned(),
                1 => "Only one change fits. Choose one item or wait for the tablet to sync."
                    .to_owned(),
                _ => format!(
                    "Only {room} changes fit. Choose fewer items or wait for the tablet to sync."
                ),
            }
        );
        Ok(())
    }

    pub fn submit(
        &mut self,
        items: Vec<Submission>,
        files: Vec<PathBuf>,
        parent: String,
        on_sent: impl FnOnce(&mut gpui::App) + 'static,
        cx: &mut Context<Self>,
    ) -> bool {
        let Some(client) = self.client.clone() else {
            return false;
        };
        if !self.writable() || (items.is_empty() && files.is_empty()) {
            return false;
        }
        let mut files = files;
        let mut seen = std::collections::HashSet::new();
        files.retain(|path| seen.insert(path.clone()));
        let total = items.len() + files.len();
        // A batch takes one queue entry per proposal. Don't partially send a
        // batch that already exceeds the available space at the start.
        if let Err(error) = self.check_capacity(total) {
            self.error = Some(error.to_string());
            cx.notify();
            return false;
        }
        let catalog = self.catalog.clone();
        let mut expected = self.library().unwrap().clone();
        let ticket = self.task_id + 1;
        let owner = cx.weak_entity();
        let (tx, mut rx) = watch::channel(String::new());
        cx.spawn(async move |_, cx| {
            while rx.changed().await.is_ok() {
                let status = rx.borrow_and_update().clone();
                let current = owner.update(cx, |s, cx| {
                    if s.status.is_none() || s.task_id != ticket {
                        return false;
                    }
                    if s.status.as_ref() != Some(&status) {
                        s.status = Some(status);
                        cx.notify();
                    }
                    true
                });
                if !matches!(current, Ok(true)) {
                    break;
                }
            }
        })
        .detach();
        self.task(
            Job::Write("Sending…"),
            async move {
                let mut files = if files.is_empty() {
                    Vec::new()
                } else {
                    tokio::task::spawn_blocking(move || {
                        files
                            .iter()
                            .map(|path| {
                                Import::prepare(path, &parent, total > 1)
                                    .map_err(|e| import_error(path, e))
                            })
                            .collect::<Result<Vec<_>>>()
                    })
                    .await??
                }
                .into_iter();
                let mut items = items.into_iter();
                for i in 0..total {
                    let progress = Progress {
                        current: i + 1,
                        total,
                        updates: &tx,
                    };
                    let next = if let Some(submission) = items.next() {
                        progress.send(&client, &expected, submission).await
                    } else {
                        let file = files.next().context("Missing file")?;
                        file.send(&client, &expected, progress).await
                    };
                    match next {
                        Ok(lib) => expected = lib,
                        Err(err) => {
                            let err = if total == 1 {
                                err
                            } else {
                                let sent = if err.is::<UnconfirmedChange>() {
                                    "confirmed"
                                } else {
                                    "sent"
                                };
                                let message = format!("{i} of {total} changes {sent}. {err}");
                                err.context(message)
                            };
                            let sent = if i > 0 {
                                Some(Catalog::prepare(catalog, expected).await?)
                            } else {
                                None
                            };
                            return Ok((sent, Some(err)));
                        }
                    }
                }
                Ok((Some(Catalog::prepare(catalog, expected).await?), None))
            },
            move |s, (lib, err), cx| {
                if let Some(l) = lib {
                    s.replace(l, cx);
                }
                if let Some(error) = err {
                    // A lost receipt is ambiguous. A fresh proposal would use a
                    // new ID and could import the same file twice.
                    if error.is::<UnconfirmedChange>() {
                        if let Some(catalog) = &mut s.catalog {
                            catalog.source.writable = false;
                        }
                        s.last_refresh = None;
                    }
                    return Err(error);
                }
                cx.defer(on_sent);
                Ok(())
            },
            cx,
        );
        true
    }
}

struct Progress<'a> {
    current: usize,
    total: usize,
    updates: &'a watch::Sender<String>,
}

impl Progress<'_> {
    fn report(&self, label: &str) {
        let status = if self.total == 1 {
            label.to_owned()
        } else {
            format!("{}/{} · {label}", self.current, self.total)
        };
        self.updates.send_replace(status);
    }

    async fn send(
        &self,
        client: &Client,
        expected: &Library,
        (change, payload): Submission,
    ) -> Result<Library> {
        let Some(bytes) = payload else {
            if self.total > 1 {
                self.report("Sending…");
            }
            return client.submit_at(expected, change, None).await;
        };
        let size = bytes.len().max(1);
        let sent = Arc::new(AtomicUsize::new(0));
        let request =
            client.submit_at_with_progress(expected, change, Some(bytes), Some(sent.clone()));
        tokio::pin!(request);
        self.report("Preparing…");
        let mut previous = 0;
        loop {
            tokio::select! {
                result = &mut request => return result,
                _ = tokio::time::sleep(Duration::from_millis(200)) => {
                    let count = sent.load(Ordering::Relaxed);
                    if count >= size {
                        // Handing the last byte to HTTP does not confirm the upload.
                        self.report("Confirming…");
                        return request.await;
                    }
                    let percent = count * 100 / size;
                    if count > 0 && previous != percent {
                        if self.total == 1 {
                            self.report(&format!("Sending {percent}%"));
                        } else {
                            self.report(&format!("{percent}%"));
                        }
                        previous = percent;
                    }
                }
            }
        }
    }
}

// Hold each selected file open until its turn. Preflight reads only the PDF
// edges or archive directory. Materialize and encrypt one payload at a time.
struct Import {
    path: PathBuf,
    file: std::fs::File,
    change: Change,
    size: usize,
    modified: Option<std::time::SystemTime>,
}

impl Import {
    fn prepare(path: &Path, parent: &str, batch: bool) -> Result<Self> {
        let format = path
            .extension()
            .and_then(|s| s.to_str())
            .unwrap_or("")
            .to_ascii_lowercase();
        let change = Change::Upload {
            parent: parent.to_owned(),
            name: path
                .file_stem()
                .and_then(|s| s.to_str())
                .context("Invalid file name.")?
                .to_owned(),
            format: format.clone(),
        };
        change.validate(true)?;
        ensure!(path.metadata()?.is_file(), "Choose a file.");
        let mut file = std::fs::File::open(path)?;
        let metadata = file.metadata()?;
        ensure!(
            metadata.is_file() && (1..=MAX_UPLOAD as u64).contains(&metadata.len()),
            "Choose a file between 1 byte and 64 MiB."
        );
        if batch {
            crate::protocol::preflight_upload(&format, &mut file)?;
        }
        Ok(Self {
            path: path.to_owned(),
            file,
            change,
            size: metadata.len() as usize,
            modified: metadata.modified().ok(),
        })
    }

    async fn send(
        self,
        client: &Client,
        expected: &Library,
        progress: Progress<'_>,
    ) -> Result<Library> {
        use tokio::io::AsyncReadExt;
        let Self {
            file,
            change,
            path,
            size,
            modified,
        } = self;
        let result = async {
            let mut file = tokio::fs::File::from_std(file);
            let unchanged = |info: std::fs::Metadata| {
                info.len() == size as u64 && info.modified().ok() == modified
            };
            const CHANGED: &str = "File changed while importing. Try again.";
            ensure!(unchanged(file.metadata().await?), CHANGED);
            let mut bytes = Vec::with_capacity(size + Change::UPLOAD_OVERHEAD);
            bytes.resize(size, 0);
            file.read_exact(&mut bytes).await?;
            ensure!(unchanged(file.metadata().await?), CHANGED);
            progress.send(client, expected, (change, Some(bytes))).await
        }
        .await;
        result.map_err(|err| import_error(&path, err))
    }
}

fn import_error(path: &Path, error: anyhow::Error) -> anyhow::Error {
    let name = path.file_name().unwrap_or_default().to_string_lossy();
    let message = if error.is::<UnconfirmedChange>() {
        format!(
            "Upload unconfirmed for “{name}”. Refresh and check My files before sending it again."
        )
    } else if let Some(io) = error.downcast_ref::<std::io::Error>() {
        let text = match io.kind() {
            std::io::ErrorKind::NotFound => "File no longer exists.",
            std::io::ErrorKind::PermissionDenied => "Permission to read this file was denied.",
            std::io::ErrorKind::UnexpectedEof => "File changed while importing. Try again.",
            _ => "Could not read the file.",
        };
        format!("Could not import “{name}”. {text}")
    } else {
        format!("Could not import “{name}”. {error}")
    };
    error.context(message)
}
