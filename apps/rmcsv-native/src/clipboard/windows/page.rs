//! Page copies work independently of clipboard sync.
use std::ptr;
use windows_sys::{
    Win32::{
        Foundation::{GlobalFree, HGLOBAL},
        System::{DataExchange::*, Memory::*, Ole::CF_DIB},
        UI::Input::KeyboardAndMouse::GetActiveWindow,
    },
    core::w,
};

const FAILED: &str = "Could not copy the page.";

pub(crate) struct Page {
    pub(super) png: Block,
    pub(super) dib: Block,
}

impl Page {
    // Stage both formats on the export worker. Only publishing them needs the window thread.
    pub(crate) fn prepare(
        png: Vec<u8>,
        pixels: image::RgbaImage,
        check: impl Fn() -> anyhow::Result<()>,
    ) -> anyhow::Result<Self> {
        check()?;
        let native_png = Block::new(&png)?;
        drop(png);
        let pixels = image::DynamicImage::ImageRgba8(pixels).into_rgb8();
        check()?;
        // 24-bit BMP has a 14-byte file header, 40-byte BITMAPINFOHEADER
        // and DWORD-aligned rows. Page dimensions are capped by the renderer.
        let stride = (pixels.width() as usize * 3).next_multiple_of(4);
        let mut bmp = Vec::with_capacity(54 + stride * pixels.height() as usize);
        image::codecs::bmp::BmpEncoder::new(&mut bmp).encode(
            &pixels,
            pixels.width(),
            pixels.height(),
            image::ExtendedColorType::Rgb8,
        )?;
        drop(pixels);
        check()?;
        // CF_DIB begins at BITMAPINFOHEADER, without the 14-byte file header.
        let dib = Block::new(&bmp[14..])?;
        Ok(Self {
            png: native_png,
            dib,
        })
    }
}

pub(crate) fn version() -> u32 {
    // SAFETY: the sequence number is read-only and takes no arguments.
    unsafe { GetClipboardSequenceNumber() }
}

pub(super) struct Block(HGLOBAL);

// SAFETY: A block exclusively owns an unlocked process-heap allocation. No
// pointer outlives the lock in new(), and publishing consumes the block.
unsafe impl Send for Block {}

impl Block {
    pub(super) fn new(bytes: &[u8]) -> anyhow::Result<Self> {
        // SAFETY: this allocation is exclusively owned until transferred
        // to the clipboard, and is unlocked before SetClipboardData.
        unsafe {
            let memory = GlobalAlloc(GMEM_MOVEABLE | GMEM_ZEROINIT, bytes.len());
            anyhow::ensure!(!memory.is_null(), FAILED);
            let block = Self(memory);
            let dst = GlobalLock(memory);
            anyhow::ensure!(!dst.is_null(), FAILED);
            ptr::copy_nonoverlapping(bytes.as_ptr(), dst.cast(), bytes.len());
            GlobalUnlock(memory);
            Ok(block)
        }
    }

    pub(super) fn publish(self, format: u32) -> bool {
        // SAFETY: copy_page has opened and emptied the clipboard.
        if format == 0 || unsafe { SetClipboardData(format, self.0) }.is_null() {
            return false;
        }
        std::mem::forget(self);
        true
    }
}
impl Drop for Block {
    fn drop(&mut self) {
        // SAFETY: a successfully published block no longer reaches Drop.
        unsafe {
            GlobalFree(self.0);
        }
    }
}

pub(crate) fn copy_page(expected: u32, page: Page) -> Result<(), &'static str> {
    // SAFETY: use this thread's active window as the clipboard owner.
    // Recheck the sequence while holding the clipboard, then close it on
    // every path. Either of the two image formats is usable on its own.
    unsafe {
        let owner = GetActiveWindow();
        if owner.is_null() || OpenClipboard(owner) == 0 {
            return Err("Clipboard busy. Try copying the page again.");
        }
        let result = if expected != version() {
            Err("Clipboard changed. Kept the newer item.")
        } else if EmptyClipboard() == 0 {
            Err(FAILED)
        } else {
            let wrote_png = page.png.publish(RegisterClipboardFormatW(w!("PNG")));
            let wrote_dib = page.dib.publish(CF_DIB.into());
            if wrote_png || wrote_dib {
                Ok(())
            } else {
                Err(FAILED)
            }
        };
        CloseClipboard();
        result
    }
}
