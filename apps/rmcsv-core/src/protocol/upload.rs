//! Check the tablet's basic import requirements before occupying a queue slot.
//! Only inspect the archive index and small descriptors, never expand the book.
use super::snapshot::document_id;
use anyhow::{Context, Result, ensure};
use serde::Deserialize;
use std::io::{BufReader, Cursor, Read, Seek, SeekFrom};
use zip::ZipArchive;

pub const MAX_UPLOAD: usize = 64 << 20;

pub(super) fn validate(format: &str, file: &[u8]) -> Result<()> {
    ensure!(
        (1..=MAX_UPLOAD).contains(&file.len()),
        "Choose a file between 1 byte and 64 MiB."
    );
    if format == "pdf" {
        return pdf(
            &file[..1024.min(file.len())],
            &file[file.len().saturating_sub(65536)..],
        );
    }
    archive(format, Cursor::new(file))
}

/// Check a multi-file selection before the first proposal is sent. Submitting
/// still validates the actual bytes, since files can change after selection.
pub fn preflight_upload(format: &str, file: &mut std::fs::File) -> Result<()> {
    file.rewind()?;
    if format == "pdf" {
        let len = file.metadata()?.len();
        let mut header = vec![0; len.min(1024) as usize];
        file.read_exact(&mut header)?;
        let mut tail = vec![0; len.min(65536) as usize];
        file.seek(SeekFrom::End(-(tail.len() as i64)))?;
        file.read_exact(&mut tail)?;
        pdf(&header, &tail)?;
    } else {
        archive(format, BufReader::new(&mut *file))?;
    }
    file.rewind()?;
    Ok(())
}

fn pdf(start: &[u8], end: &[u8]) -> Result<()> {
    ensure!(
        start.windows(5).any(|b| b == b"%PDF-") && end.windows(5).any(|b| b == b"%%EOF"),
        "Choose a complete PDF."
    );
    Ok(())
}

fn archive(format: &str, reader: impl Read + Seek) -> Result<()> {
    let mut archive = ZipArchive::new(reader).context("Choose a valid EPUB or .rmdoc archive.")?;
    ensure!(
        archive.len() <= 20_000,
        "The archive exceeds the tablet's 20,000-file limit."
    );
    let mut remaining = 256_u64 << 20;
    for i in 0..archive.len() {
        let item = archive
            .by_index_raw(i)
            .context("Could not read the archive index.")?;
        let name = item.name().strip_suffix('/').unwrap_or(item.name());
        ensure!(
            !item.encrypted()
                && !item.is_symlink()
                && name.len() <= 1024
                && !name.contains(['\\', ':'])
                && !name.chars().any(char::is_control)
                && name.split('/').all(|s| !matches!(s, "" | "." | "..")),
            "The archive contains an unsupported entry."
        );
        remaining = remaining
            .checked_sub(item.size())
            .context("The expanded archive exceeds 256 MiB.")?;
    }
    match format {
        "epub" => {
            ensure!(
                member(&mut archive, "mimetype", 20)
                    .is_ok_and(|bytes| bytes == b"application/epub+zip")
                    && nonempty(&mut archive, "META-INF/container.xml"),
                "Choose an EPUB with a valid mimetype and container."
            );
            Ok(())
        }
        "rmdoc" => notebook(&mut archive),
        _ => anyhow::bail!("Choose a PDF, EPUB or .rmdoc file."),
    }
}

fn member(archive: &mut ZipArchive<impl Read + Seek>, name: &str, limit: u64) -> Result<Vec<u8>> {
    let item = archive
        .by_name(name)
        .context("The archive is missing a descriptor.")?;
    ensure!(
        item.is_file() && item.size() <= limit,
        "Invalid archive descriptor."
    );
    let mut bytes = Vec::new();
    item.take(limit + 1)
        .read_to_end(&mut bytes)
        .context("Could not read the archive descriptor.")?;
    ensure!(bytes.len() as u64 <= limit, "Archive descriptor too large.");
    Ok(bytes)
}

fn nonempty(archive: &mut ZipArchive<impl Read + Seek>, name: &str) -> bool {
    archive
        .by_name(name)
        .is_ok_and(|f| f.is_file() && f.size() != 0)
}

fn notebook(archive: &mut ZipArchive<impl Read + Seek>) -> Result<()> {
    #[derive(Deserialize)]
    struct Content {
        #[serde(default, rename = "fileType")]
        format: String,
    }
    let id = archive
        .file_names()
        .filter(|name| !name.contains('/'))
        .find_map(|name| name.strip_suffix(".content"))
        .filter(|id| document_id(id))
        .context("The .rmdoc has no notebook descriptor.")?
        .to_owned();
    ensure!(
        archive.file_names().all(|name| {
            name.strip_prefix(&id).is_some_and(|rest| {
                rest.starts_with(['.', '/'])
                    && (rest == ".content" || rest.contains('/') || !rest.ends_with(".content"))
            })
        }),
        "Choose a .rmdoc containing a single notebook."
    );
    let data = member(archive, &format!("{id}.content"), 8 << 20)?;
    let content: Content = serde_json::from_slice(&data).context("Invalid notebook descriptor.")?;
    match content.format.as_str() {
        "pdf" | "epub" => ensure!(
            nonempty(archive, &format!("{id}.{}", content.format)),
            "The notebook archive is missing its original PDF or EPUB."
        ),
        "" | "notebook" => {}
        _ => anyhow::bail!("Unsupported notebook format."),
    }
    Ok(())
}
