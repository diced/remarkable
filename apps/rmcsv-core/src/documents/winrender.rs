//! Render the original, selectable PDF under the same ink used by exports.
//! No decrypted file is passed to a helper or written to disk.
use super::Document;
use anyhow::{Context, Result, ensure};
use resvg::tiny_skia::Pixmap;
use windows::{
    Data::Pdf::{PdfDocument, PdfPage, PdfPageRenderOptions},
    Foundation::Rect,
    Graphics::Imaging::{
        BitmapAlphaMode, BitmapDecoder, BitmapEncoder, BitmapPixelFormat, BitmapTransform,
        ColorManagementMode, ExifOrientationMode,
    },
    Storage::Streams::{DataWriter, InMemoryRandomAccessStream},
    Win32::System::Com::{CO_MTA_USAGE_COOKIE, CoIncrementMTAUsage},
    core::Owned,
};

// The pool can retire the worker that opened a PDF before its next page
// is requested. Keep the multithreaded apartment scoped to the document.
struct Apartment {
    _cookie: Owned<CO_MTA_USAGE_COOKIE>,
}

// SAFETY: MTA usage cookies can be released on any thread. The cookie is
// never dereferenced and Owned calls CoDecrementMTAUsage exactly once.
unsafe impl Send for Apartment {}
unsafe impl Sync for Apartment {}

pub(super) struct NativePdf {
    document: PdfDocument,
    // PdfDocument may read the input stream lazily.
    _source: InMemoryRandomAccessStream,
    // Drop after both WinRT objects.
    _apartment: Apartment,
}

impl NativePdf {
    fn load(bytes: &[u8]) -> Result<Self> {
        // SAFETY: take sole ownership of a new, process-wide MTA reference.
        let apartment = Apartment {
            _cookie: unsafe { Owned::new(CoIncrementMTAUsage()?) },
        };
        let source = InMemoryRandomAccessStream::new()?;
        let writer = DataWriter::CreateDataWriter(&source)?;
        // Bound the extra staging copy for a large PDF.
        for chunk in bytes.chunks(1 << 20) {
            writer.WriteBytes(chunk)?;
            ensure!(
                writer.StoreAsync()?.join()? as usize == chunk.len(),
                "Incomplete PDF in memory"
            );
        }
        ensure!(writer.FlushAsync()?.join()?, "Incomplete PDF in memory");
        writer.DetachStream()?;
        source.Seek(0)?;
        let document = PdfDocument::LoadFromStreamAsync(&source)?.join()?;
        ensure!(
            (1..=20_000).contains(&document.PageCount()?),
            "Invalid PDF page count"
        );
        Ok(Self {
            document,
            _source: source,
            _apartment: apartment,
        })
    }
}

impl Document {
    // Serialize the initial stream copy across concurrent thumbnails. A failed
    // WinRT open leaves the cell empty so Retry can try the original bytes again.
    fn windows_pdf(&self) -> Result<&NativePdf> {
        if let Some(pdf) = self.native_pdf.get() {
            return Ok(pdf);
        }
        let _opening = self.opening_pdf.lock().unwrap_or_else(|e| e.into_inner());
        if let Some(pdf) = self.native_pdf.get() {
            return Ok(pdf);
        }
        let source = self.original().context("Missing original PDF")?;
        let pdf = NativePdf::load(source)?;
        Ok(self.native_pdf.get_or_init(|| pdf))
    }

    // WinRT documents are agile. Use a separate page and stream per render.
    pub(super) fn draw_pdf(&self, index: usize, target: &mut Pixmap, rect: [f64; 4]) -> Result<()> {
        let pdf = self.windows_pdf()?;
        let page = pdf.document.GetPage(index.try_into()?)?;
        let result = render(&page, target, rect);
        let _ = page.Close();
        result
    }
}

fn render(page: &PdfPage, target: &mut Pixmap, [x, y, w, h]: [f64; 4]) -> Result<()> {
    ensure!(
        [x, y, w, h].into_iter().all(f64::is_finite) && w > 0. && h > 0.,
        "Invalid PDF placement"
    );
    // Never allocate the whole zoomed page. An extended notebook sheet can
    // put the entire PDF outside this tile, leaving just the native strokes.
    let left = x.max(0.);
    let top = y.max(0.);
    let right = (x + w).min(f64::from(target.width()));
    let bottom = (y + h).min(f64::from(target.height()));
    if left >= right || top >= bottom {
        return Ok(());
    }
    let col = left.round() as u32;
    let row = top.round() as u32;
    let width = right.round() as u32 - col;
    let height = bottom.round() as u32 - row;
    if width == 0 || height == 0 {
        return Ok(());
    }

    let options = PdfPageRenderOptions::new()?;
    if left > x || top > y || right < x + w || bottom < y + h {
        // SourceRect uses rotated page DIPs. Clamp after rounding to f32
        // so tiles on the bottom and right edges stay inside the page.
        let size = page.Size()?;
        let sx = ((left - x) / w * f64::from(size.Width)) as f32;
        let sy = ((top - y) / h * f64::from(size.Height)) as f32;
        let ex = (((right - x) / w * f64::from(size.Width)) as f32).min(size.Width);
        let ey = (((bottom - y) / h * f64::from(size.Height)) as f32).min(size.Height);
        options.SetSourceRect(Rect {
            X: sx,
            Y: sy,
            Width: ex - sx,
            Height: ey - sy,
        })?;
    }
    options.SetDestinationWidth(width)?;
    options.SetDestinationHeight(height)?;
    options.SetIsIgnoringHighContrast(true)?;
    // BMP keeps this in-memory hop uncompressed. Let WIC handle stride,
    // row direction and RGBA conversion before composing the ink.
    options.SetBitmapEncoderId(BitmapEncoder::BmpEncoderId()?)?;
    let stream = InMemoryRandomAccessStream::new()?;
    page.RenderWithOptionsToStreamAsync(&stream, &options)?
        .join()?;
    stream.Seek(0)?;
    let decoder = BitmapDecoder::CreateAsync(&stream)?.join()?;
    ensure!(
        decoder.PixelWidth()? == width && decoder.PixelHeight()? == height,
        "Unexpected PDF bitmap size"
    );
    let pixels = decoder
        .GetPixelDataTransformedAsync(
            BitmapPixelFormat::Rgba8,
            BitmapAlphaMode::Premultiplied,
            &BitmapTransform::new()?,
            ExifOrientationMode::IgnoreExifOrientation,
            ColorManagementMode::DoNotColorManage,
        )?
        .join()?
        .DetachPixelData()?;
    let stride = target.width() as usize * 4;
    let part = width as usize * 4;
    ensure!(
        pixels.len() == part * height as usize,
        "Truncated PDF bitmap"
    );
    let dst = target.data_mut();
    for (i, line) in pixels.chunks_exact(part).enumerate() {
        let start = (row as usize + i) * stride + col as usize * 4;
        dst[start..start + part].copy_from_slice(line);
    }
    Ok(())
}
