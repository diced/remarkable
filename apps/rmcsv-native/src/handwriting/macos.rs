//! Keep Vision's model and caches out of the desktop process. Each scan owns
//! one worker, rotated on long scans and killed when the scan is cancelled.
use super::Line;
use crate::documents::InkTile;
use anyhow::{Context, Result, anyhow, ensure};
use std::{
    io::{self, Read, Write},
    process::Stdio,
    time::Duration,
};
use tokio::{
    io::{AsyncReadExt, AsyncWriteExt},
    process::{Child, Command},
    time::timeout,
};
use zeroize::Zeroizing;

const TILES_PER_WORKER: usize = 48;
const MAX_REPLY: usize = 2 * 1024 * 1024;

fn pixel_count(width: u32, height: u32) -> Result<usize> {
    ensure!(
        (1..=4096).contains(&width) && (1..=4096).contains(&height),
        "Unsupported handwriting image size"
    );
    Ok((width * height) as usize)
}

#[derive(Default)]
pub(super) struct Engine {
    worker: Option<Child>,
    processed: usize,
}

impl Engine {
    pub(super) async fn recognize(&mut self, tile: InkTile) -> Result<Vec<Line>> {
        ensure!(
            tile.gray.len() == pixel_count(tile.width, tile.height)?,
            "Incomplete handwriting image"
        );
        // Taking ownership for this call also kills the worker if the caller
        // drops the future mid-transfer. Never reuse a partial reply.
        let mut child = match self.worker.take() {
            Some(child) => child,
            None => {
                self.processed = 0;
                Command::new(std::env::current_exe()?)
                    .arg("--recognize-handwriting")
                    .stdin(Stdio::piped())
                    .stdout(Stdio::piped())
                    .stderr(Stdio::null())
                    .kill_on_drop(true)
                    .spawn()?
            }
        };
        // Loading Vision on the first request can take tens of seconds.
        let mut lines = timeout(Duration::from_secs(90), exchange(&mut child, &tile))
            .await
            .context("Handwriting recognition timed out")??;
        self.processed += 1;
        if self.processed < TILES_PER_WORKER {
            self.worker = Some(child);
        }
        let on_page = |bounds: &mut [f32; 4]| {
            bounds[1] = tile.top + tile.span * bounds[1];
            bounds[3] *= tile.span;
        };
        lines.retain_mut(|line| {
            line.y = tile.top + tile.span * line.y;
            if !(tile.keep_top..tile.keep_bottom).contains(&line.y) {
                return false;
            }
            on_page(&mut line.bounds);
            for word in &mut line.words {
                on_page(&mut word.bounds);
            }
            true
        });
        Ok(lines)
    }
}

async fn exchange(child: &mut Child, tile: &InkTile) -> Result<Vec<Line>> {
    let input = child.stdin.as_mut().context("Missing recognition input")?;
    let output = child
        .stdout
        .as_mut()
        .context("Missing recognition output")?;
    input.write_u32_le(tile.width).await?;
    input.write_u32_le(tile.height).await?;
    input.write_all(&tile.gray).await?;
    let size = output.read_u32_le().await? as usize;
    ensure!(
        (1..=MAX_REPLY).contains(&size),
        "Vision could not read this page"
    );
    let mut reply = Zeroizing::new(vec![0; size]);
    output.read_exact(&mut reply).await?;
    serde_json::from_slice(&reply).map_err(|_| anyhow!("Invalid recognition result"))
}

unsafe extern "C" {
    fn rmcsv_recognize_ink(
        pixels: *const u8,
        width: isize,
        height: isize,
        output: *mut u8,
        capacity: isize,
    ) -> isize;
}

/// This entry point runs before starting GPUI or opening a library.
pub(crate) fn worker() -> Result<()> {
    let mut input = io::stdin().lock();
    let mut output = io::stdout().lock();
    let mut reply = Zeroizing::new(vec![0; MAX_REPLY]);
    for _ in 0..TILES_PER_WORKER {
        let mut header = [0; 8];
        if let Err(err) = input.read_exact(&mut header) {
            if err.kind() == io::ErrorKind::UnexpectedEof {
                break;
            }
            return Err(err.into());
        }
        let width = u32::from_le_bytes(header[..4].try_into()?);
        let height = u32::from_le_bytes(header[4..].try_into()?);
        let mut pixels = Zeroizing::new(vec![0; pixel_count(width, height)?]);
        input.read_exact(&mut pixels)?;
        // SAFETY: The buffers have exactly the specified capacities and Swift
        // reads and writes synchronously without retaining their pointers.
        let len = unsafe {
            rmcsv_recognize_ink(
                pixels.as_ptr(),
                width as isize,
                height as isize,
                reply.as_mut_ptr(),
                MAX_REPLY as isize,
            )
        } as usize;
        ensure!(len <= MAX_REPLY, "Invalid recognition length");
        output.write_all(&(len as u32).to_le_bytes())?;
        output.write_all(&reply[..len])?;
        output.flush()?;
    }
    Ok(())
}
