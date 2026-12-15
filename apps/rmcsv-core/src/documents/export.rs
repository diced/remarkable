use super::{Check, Document, Files, pdf};
use anyhow::{Context, Result, ensure};
use base64::engine::general_purpose::STANDARD;
use image::ImageEncoder;
use std::io::{Cursor, Read, Seek, Write};
use std::sync::Arc;
use zip::{CompressionMethod, ZipArchive, ZipWriter, write::SimpleFileOptions};

pub(super) const LIMIT: usize = 256 << 20;
pub(super) const RASTER_WIDTH: u32 = 2560;

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum Format {
    Pdf,
    PdfZip,
    Png,
    Svg,
    Rmdoc,
    OriginalPdf,
    Epub,
}

impl Format {
    /// The outer file extension used by Save As before rendering starts.
    pub fn extension(self, pages: usize) -> &'static str {
        match self {
            Self::Pdf | Self::OriginalPdf => "pdf",
            Self::PdfZip => "zip",
            Self::Png | Self::Svg if pages > 1 => "zip",
            Self::Png => "png",
            Self::Svg => "svg",
            Self::Rmdoc => "rmdoc",
            Self::Epub => "epub",
        }
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum Paper {
    Lined,
    Blank,
}

pub struct ExportInfo {
    pub extension: &'static str,
    pub warnings: Vec<String>,
}
impl ExportInfo {
    pub(super) fn with_bytes(self, bytes: Vec<u8>) -> Export {
        Export {
            bytes,
            extension: self.extension,
            warnings: self.warnings,
        }
    }
}

pub struct Export {
    pub bytes: Vec<u8>,
    pub extension: &'static str,
    pub warnings: Vec<String>,
}

#[derive(Clone, Copy)]
pub struct OutputPage<'a> {
    pub doc: &'a Document,
    pub index: usize,
    /// Percentages measured in display coordinates, left, top, right, bottom.
    pub crop: [f64; 4],
    pub note: Option<Paper>,
}

fn member(path: &str, id: &str) -> bool {
    let top = path.split('/').next().unwrap_or_default();
    top == id
        || top
            .strip_prefix(id)
            .and_then(|v| v.strip_prefix('.'))
            .is_some_and(|v| !matches!(v, "local" | "thumbnails" | "cache" | "rmdoc"))
}
fn safe_path(name: &str) -> bool {
    !name.contains(['\\', ':'])
        && !name.chars().any(char::is_control)
        && name.split('/').all(|s| !matches!(s, "" | "." | ".."))
}

/// Pending uploads have one native archive rather than a published file tree.
pub(super) fn unpack(data: &[u8], check: &mut Check<'_>) -> Result<(String, Files)> {
    unpack_with_limit(data, LIMIT, check)
}

pub(super) fn unpack_with_limit(
    data: &[u8],
    available: usize,
    check: &mut Check<'_>,
) -> Result<(String, Files)> {
    let mut archive = ZipArchive::new(Cursor::new(data))?;
    ensure!(archive.len() <= 80_000, "Too many archived files");
    let mut budget = available.min(LIMIT);
    let mut files = Files::new();
    for i in 0..archive.len() {
        check()?;
        let mut entry = archive.by_index(i)?;
        if entry.is_dir() {
            continue;
        }
        let name = entry.name().to_owned();
        ensure!(safe_path(&name) && entry.is_file(), "Invalid archive entry");
        let size = usize::try_from(entry.size())?;
        budget = budget.checked_sub(size).context(if available < LIMIT {
            "Choose up to 256 MiB of source files per draft."
        } else {
            "Expanded archive is too large"
        })?;
        // Allocate the declared size once. Read through EOF for the CRC
        // check and reject members longer or shorter than promised.
        let mut bytes = vec![0; size];
        for chunk in bytes.chunks_mut(256 << 10) {
            check()?;
            entry.read_exact(chunk)?;
        }
        ensure!(entry.read(&mut [0])? == 0, "Invalid archive size");
        ensure!(
            files.insert(name, bytes).is_none(),
            "Duplicate archive entry"
        );
    }
    let mut roots = files
        .keys()
        .filter(|p| !p.contains('/'))
        .filter_map(|p| p.strip_suffix(".content"));
    let id = roots.next().context("Missing document content")?.to_owned();
    ensure!(
        roots.next().is_none() && !id.is_empty(),
        "Expected one document per archive"
    );
    Ok((id, files))
}

fn start_entry<W: Write + Seek>(zip: &mut ZipWriter<W>, name: &str) -> Result<()> {
    ensure!(safe_path(name), "Invalid archive entry name");
    let options = SimpleFileOptions::default().compression_method(CompressionMethod::Stored);
    zip.start_file(name, options)?;
    Ok(())
}

fn write_png(dest: impl Write, pixels: &image::RgbaImage) -> Result<()> {
    image::codecs::png::PngEncoder::new(dest).write_image(
        pixels.as_raw(),
        pixels.width(),
        pixels.height(),
        image::ExtendedColorType::Rgba8,
    )?;
    Ok(())
}

impl super::PreviewCache {
    /// Render at full PNG export resolution. A caller that also needs a native
    /// bitmap can reuse the original pixels without decoding the PNG.
    pub fn render_png_checked(
        &self,
        doc: &Arc<Document>,
        index: usize,
        output: impl Write,
        mut check: impl FnMut() -> Result<()>,
    ) -> Result<(image::RgbaImage, Option<Arc<str>>)> {
        let (pixels, warning) = self.render_checked(doc, index, RASTER_WIDTH, None, &mut check)?;
        check()?;
        write_png(super::output::Limited::new(output, LIMIT), &pixels)?;
        check()?;
        Ok((pixels, warning))
    }
}

impl Document {
    pub fn export(
        &self,
        format: Format,
        pages: &[usize],
        title: &str,
        progress: impl FnMut(usize, usize) -> Result<()>,
    ) -> Result<Export> {
        let mut bytes = Cursor::new(Vec::new());
        let info = self.export_to(format, pages, title, &mut bytes, progress)?;
        Ok(info.with_bytes(bytes.into_inner()))
    }

    /// The output starts at position zero in an empty file or buffer. Callers
    /// own the destination and discard partial output on error or cancellation.
    pub fn export_to(
        &self,
        format: Format,
        pages: &[usize],
        title: &str,
        writer: impl Write + Seek,
        progress: impl FnMut(usize, usize) -> Result<()>,
    ) -> Result<ExportInfo> {
        self.export_to_checked(format, pages, title, writer, progress, || Ok(()))
    }

    /// Poll cancellation between expensive stages independently of UI progress.
    pub fn export_to_checked(
        &self,
        format: Format,
        pages: &[usize],
        title: &str,
        writer: impl Write + Seek,
        mut progress: impl FnMut(usize, usize) -> Result<()>,
        mut check: impl FnMut() -> Result<()>,
    ) -> Result<ExportInfo> {
        check()?;
        let mut out = super::output::Limited::new(writer, LIMIT);
        match format {
            Format::Rmdoc => {
                if let Some(bytes) = &self.pending_archive {
                    progress(1, 1)?;
                    out.write_all(bytes)?;
                } else {
                    ensure!(
                        self.files.contains_key(&format!("{}.metadata", self.id)),
                        "A native archive is unavailable until the document syncs"
                    );
                    let mut zip = ZipWriter::new(out);
                    let entries = self.files.iter().filter(|(path, _)| member(path, &self.id));
                    let total = entries.clone().count();
                    for (position, (name, data)) in entries.enumerate() {
                        check()?;
                        progress(position + 1, total)?;
                        start_entry(&mut zip, name)?;
                        zip.write_all(data)?;
                    }
                    progress(total, total)?;
                    zip.finish()?;
                }
                return Ok(ExportInfo {
                    extension: "rmdoc",
                    warnings: vec![],
                });
            }
            Format::OriginalPdf | Format::Epub => {
                progress(1, 1)?;
                let extension = if format == Format::OriginalPdf {
                    "pdf"
                } else {
                    "epub"
                };
                let bytes = self
                    .files
                    .get(&format!("{}.{extension}", self.id))
                    .context("Original unavailable")?;
                out.write_all(bytes)?;
                return Ok(ExportInfo {
                    extension,
                    warnings: vec![],
                });
            }
            _ => (),
        }
        ensure!(
            !pages.is_empty() && pages.len() <= 20_000,
            "Select one or more pages"
        );
        if format == Format::Pdf {
            let items: Vec<_> = pages
                .iter()
                .map(|&index| OutputPage {
                    doc: self,
                    index,
                    crop: [0.; 4],
                    note: None,
                })
                .collect();
            return pdf::assemble_to_checked(&items, out, LIMIT, progress, check);
        }
        let extension = match format {
            Format::PdfZip => "pdf",
            Format::Png => "png",
            Format::Svg => "svg",
            _ => unreachable!(),
        };
        let mut warnings = Vec::new();
        let mut title = title
            .chars()
            .filter(|c| !c.is_control() && !matches!(c, '/' | '\\' | ':'))
            .take(120)
            .collect::<String>();
        // Leave room for -p20000-20000.pdf on filesystems with a 255-byte limit.
        title.truncate(title.floor_char_boundary(255 - "-p20000-20000.pdf".len()));
        if title.trim_matches([' ', '.']).is_empty() {
            title = "Page".into();
        }
        let digits = self.pages.len().to_string().len();
        let mut copies = std::collections::HashMap::new();
        let mut renderer = self.renderer();
        let mut individual = pdf::individual(self);
        let combined = format.extension(pages.len()) == "zip";
        // Store each PNG, SVG or individual PDF directly in the appropriate
        // entry. The ZIP never needs a second in-memory PDF or image buffer.
        enum Target<W: Write + Seek> {
            One(W),
            Zip(Box<ZipWriter<W>>),
        }
        let mut target = if combined {
            Target::Zip(Box::new(ZipWriter::new(out)))
        } else {
            Target::One(out)
        };
        for (position, &index) in pages.iter().enumerate() {
            check()?;
            progress(position + 1, pages.len())?;
            let p = self.page(index)?;
            let dest: &mut dyn Write = match &mut target {
                Target::One(file) => file,
                Target::Zip(zip) => {
                    let n = copies.entry(index).or_insert(0);
                    *n += 1;
                    let suffix = if *n == 1 {
                        String::new()
                    } else {
                        format!("-{n}")
                    };
                    start_entry(
                        zip,
                        &format!("{title}-p{:0digits$}{suffix}.{extension}", index + 1),
                    )?;
                    zip.as_mut()
                }
            };
            let mut page_warnings = match format {
                Format::PdfZip => {
                    individual(
                        index,
                        dest,
                        &mut || progress(position + 1, pages.len()),
                        &mut check,
                    )?
                    .warnings
                }
                Format::Png => {
                    let (image, warnings) = renderer.paint(p, RASTER_WIDTH)?;
                    check()?;
                    write_png(dest, &image)?;
                    warnings
                }
                Format::Svg => {
                    let art = super::scene::artwork(self, p, true)?;
                    check()?;
                    if p.visible_source().is_some() {
                        let insert = art.svg.find('>').context("Invalid page drawing")? + 1;
                        let (header, drawing) = art.svg.as_bytes().split_at(insert);
                        dest.write_all(header)?;
                        dest.write_all(br#"<image width="100%" height="100%" preserveAspectRatio="none" xlink:href="data:image/png;base64,"#)?;
                        let mut encoder = base64::write::EncoderWriter::new(&mut *dest, &STANDARD);
                        let surface = renderer.surface(p, RASTER_WIDTH)?;
                        check()?;
                        encoder.write_all(&surface.encode_png()?)?;
                        encoder.finish()?;
                        drop(encoder);
                        dest.write_all(br#""/>"#)?;
                        dest.write_all(drawing)?;
                    } else {
                        dest.write_all(art.svg.as_bytes())?;
                    }
                    art.warnings
                }
                _ => unreachable!(),
            };
            if p.markup.incomplete && format != Format::PdfZip {
                page_warnings.push(super::markup::Markup::WARNING.into());
            }
            for w in page_warnings {
                if !warnings.contains(&w) {
                    warnings.push(w);
                }
            }
        }
        progress(pages.len(), pages.len())?;
        check()?;
        if let Target::Zip(zip) = target {
            zip.finish()?;
        }
        Ok(ExportInfo {
            extension: format.extension(pages.len()),
            warnings,
        })
    }
}
