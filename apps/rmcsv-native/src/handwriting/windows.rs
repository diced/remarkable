//! Windows Ink can recognize the original pen strokes without rasterizing them.
use super::{Line, Word};
use crate::documents::InkTile;
use anyhow::{Context, Result, ensure};
use std::time::Duration;
use tokio::{runtime::Handle, task::spawn_blocking, time::timeout};
use tokio_util::sync::CancellationToken;
use windows::{
    Foundation::{Point, Rect},
    UI::Input::Inking::{
        Analysis::{
            InkAnalysisInkWord, InkAnalysisLine, InkAnalysisNodeKind, InkAnalysisStatus,
            InkAnalyzer,
        },
        InkRecognizerContainer, InkStrokeBuilder, InkStrokeContainer,
    },
    Win32::System::Com::CoIncrementMTAUsage,
    core::{Interface, Owned},
};
use windows_collections::IIterable;

// Convert the tablet's paper units to Windows device-independent pixels.
const SCALE: f32 = 96.0 / 226.0;

#[derive(Debug)]
pub(super) struct MissingLanguage;

impl std::fmt::Display for MissingLanguage {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Windows handwriting support is missing")
    }
}

impl std::error::Error for MissingLanguage {}

#[derive(Default)]
pub(super) struct Engine {
    checked_recognizer: bool,
}

impl Engine {
    pub(super) async fn recognize(&mut self, tile: InkTile) -> Result<Vec<Line>> {
        if tile.strokes.is_empty() {
            return Ok(Vec::new());
        }
        let check = !self.checked_recognizer;
        let cancel = CancellationToken::new();
        let _on_drop = cancel.clone().drop_guard();
        let task = spawn_blocking(move || analyze(tile, check, cancel));
        let lines = timeout(Duration::from_secs(90), task)
            .await
            .context("Handwriting recognition timed out")?
            .context("Windows Ink worker stopped")??;
        self.checked_recognizer = true;
        Ok(lines)
    }
}

fn analyze(tile: InkTile, check: bool, cancel: CancellationToken) -> Result<Vec<Line>> {
    // SAFETY: Own one MTA reference until all Windows Ink objects are dropped.
    let _apartment = unsafe { Owned::new(CoIncrementMTAUsage()?) };
    if check {
        ensure!(
            InkRecognizerContainer::new()?.GetRecognizers()?.Size()? > 0,
            MissingLanguage
        );
    }
    let width = tile.width * SCALE;
    let height = tile.height * SCALE;
    ensure!(
        width.is_finite() && width > 0.0 && height.is_finite() && height > 0.0,
        "Invalid ink page size"
    );
    let builder = InkStrokeBuilder::new()?;
    let strokes = InkStrokeContainer::new()?;
    for path in tile.strokes {
        ensure!(!cancel.is_cancelled(), "Recognition cancelled");
        if path.is_empty() {
            continue;
        }
        let points: IIterable<Point> = path
            .into_iter()
            .map(|[x, y]| Point {
                X: x * SCALE,
                Y: y * SCALE,
            })
            .collect::<Vec<_>>()
            .into();
        strokes.AddStroke(&builder.CreateStroke(&points)?)?;
    }

    let analyzer = InkAnalyzer::new()?;
    analyzer.AddDataForStrokes(&strokes.GetStrokes()?)?;
    let operation = analyzer.AnalyzeAsync()?;
    // Dropping a blocking task alone would leave the recognizer running.
    let analysis = Handle::current()
        .block_on(async {
            tokio::select! {
                result = operation.clone() => Some(result),
                _ = cancel.cancelled() => {
                    let _ = operation.Cancel();
                    None
                }
            }
        })
        .context("Recognition cancelled")??;
    if analysis.Status()? != InkAnalysisStatus::Updated {
        return Ok(Vec::new());
    }

    let nodes = analyzer
        .AnalysisRoot()?
        .FindNodes(InkAnalysisNodeKind::Line)?;
    let mut lines = Vec::new();
    for i in 0..nodes.Size()? {
        let line: InkAnalysisLine = nodes.GetAt(i)?.cast()?;
        let text = normalize(&line.RecognizedText()?.to_string_lossy());
        if !text.is_empty()
            && let Some(bounds) = page_bounds(line.BoundingRect()?, width, height)
        {
            let words = word_locations(&line, &text, width, height).unwrap_or_default();
            lines.push(Line {
                text,
                alternatives: Vec::new(),
                y: bounds[1] + bounds[3] * 0.5,
                bounds,
                words,
            });
        }
    }
    Ok(lines)
}

fn page_bounds(rect: Rect, width: f32, height: f32) -> Option<[f32; 4]> {
    let left = (rect.X / width).clamp(0., 1.);
    let top = (rect.Y / height).clamp(0., 1.);
    let right = ((rect.X + rect.Width) / width).clamp(0., 1.);
    let bottom = ((rect.Y + rect.Height) / height).clamp(0., 1.);
    (right > left && bottom > top).then_some([left, top, right - left, bottom - top])
}

fn normalize(text: &str) -> String {
    text.split_whitespace().collect::<Vec<_>>().join(" ")
}

fn word_locations(
    line: &InkAnalysisLine,
    text: &str,
    width: f32,
    height: f32,
) -> windows::core::Result<Vec<Word>> {
    let children = line.Children()?;
    let mut words = Vec::new();
    let mut cursor = 0;
    for i in 0..children.Size()? {
        let node = children.GetAt(i)?;
        if node.Kind()? != InkAnalysisNodeKind::InkWord {
            continue;
        }
        let word: InkAnalysisInkWord = node.cast()?;
        let token = normalize(&word.RecognizedText()?.to_string_lossy());
        if token.is_empty() {
            continue;
        }
        // Keep the line recognizer's punctuation and disambiguate repeated words.
        let Some(offset) = text[cursor..].find(&token) else {
            continue;
        };
        let start = cursor + offset;
        let end = start + token.len();
        cursor = end;
        if let Some(bounds) = page_bounds(word.BoundingRect()?, width, height) {
            words.push(Word { start, end, bounds });
        }
    }
    Ok(words)
}
