//! Core Graphics owns PDF decoding. Page references never outlive their document.
use super::markup::Markup;
use anyhow::{Context, Result, ensure};
use core_graphics::{
    base::kCGImageAlphaPremultipliedLast,
    color_space::CGColorSpace,
    context::{CGContext, CGLineCap, CGLineJoin},
    data_provider::CGDataProvider,
    geometry::{CGAffineTransform, CGPoint, CGRect, CGSize},
    path::{CGPath, CGPathElementType, SysCGPathRef},
};
use foreign_types::ForeignType;
use std::{
    cell::RefCell,
    ffi::{CStr, c_char, c_void},
    fmt::Write,
    marker::PhantomData,
    ptr::{NonNull, null, null_mut},
};

type Ref = *mut c_void;
const MEDIA_BOX: i32 = 0;
const CROP_BOX: i32 = 1;
#[link(name = "CoreGraphics", kind = "framework")]
unsafe extern "C" {
    fn CGPDFDocumentCreateWithProvider(provider: Ref) -> Ref;
    fn CGPDFDocumentRelease(document: Ref);
    fn CGPDFDocumentIsUnlocked(document: Ref) -> bool;
    fn CGPDFDocumentGetNumberOfPages(document: Ref) -> usize;
    fn CGPDFDocumentGetPage(document: Ref, one_based: usize) -> Ref;
    fn CGPDFPageGetDictionary(page: Ref) -> Ref;
    fn CGPDFDictionaryGetNumber(dict: Ref, key: *const c_char, value: *mut f64) -> bool;
    fn CGPDFDictionaryGetArray(dict: Ref, key: *const c_char, array: *mut Ref) -> bool;
    fn CGPDFDictionaryGetDictionary(dict: Ref, key: *const c_char, value: *mut Ref) -> bool;
    fn CGPDFDictionaryGetInteger(dict: Ref, key: *const c_char, value: *mut i64) -> bool;
    fn CGPDFDictionaryGetName(dict: Ref, key: *const c_char, value: *mut *const c_char) -> bool;
    fn CGPDFArrayGetCount(array: Ref) -> usize;
    fn CGPDFArrayGetArray(array: Ref, index: usize, value: *mut Ref) -> bool;
    fn CGPDFArrayGetDictionary(array: Ref, index: usize, value: *mut Ref) -> bool;
    fn CGPDFArrayGetNumber(array: Ref, index: usize, value: *mut f64) -> bool;
    fn CGPDFPageGetBoxRect(page: Ref, which: i32) -> CGRect;
    fn CGRectIntersection(a: CGRect, b: CGRect) -> CGRect;
    fn CGPDFPageGetRotationAngle(page: Ref) -> i32;
    fn CGPDFPageGetDrawingTransform(
        page: Ref,
        which: i32,
        rect: CGRect,
        angle: i32,
        preserve: bool,
    ) -> CGAffineTransform;
    fn CGContextDrawPDFPage(context: Ref, page: Ref);
    fn CGPathCreateMutable() -> SysCGPathRef;
    fn CGPathAddLines(
        path: SysCGPathRef,
        matrix: *const CGAffineTransform,
        points: *const CGPoint,
        count: usize,
    );
    fn CGPathCreateWithEllipseInRect(
        rect: CGRect,
        matrix: *const CGAffineTransform,
    ) -> SysCGPathRef;
    fn CGPathCreateCopyByStrokingPath(
        path: SysCGPathRef,
        matrix: *const CGAffineTransform,
        width: f64,
        cap: CGLineCap,
        join: CGLineJoin,
        miter: f64,
    ) -> SysCGPathRef;
    fn CGPathCreateCopyBySubtractingPath(
        path: SysCGPathRef,
        cut: SysCGPathRef,
        even_odd: bool,
    ) -> SysCGPathRef;
}

// Quartz resolves loops and self-intersections before we emit a single
// vector clip. Even-odd clipping alone leaves holes in a scribbled erasure.
pub(super) struct Path(CGPath);
impl Path {
    unsafe fn created(ptr: SysCGPathRef) -> Result<Self> {
        ensure!(!ptr.is_null(), "Unable to construct an eraser path");
        Ok(Self(unsafe { CGPath::from_ptr(ptr) }))
    }

    pub fn viewport([x, y, w, h]: [f64; 4]) -> Self {
        Self(CGPath::from_rect(
            CGRect::new(&CGPoint::new(x, y), &CGSize::new(w, h)),
            None,
        ))
    }

    pub fn eraser(
        points: impl Iterator<Item = kurbo::Point>,
        width: f64,
        area: bool,
    ) -> Result<Self> {
        let points: Vec<_> = points.map(|p| CGPoint::new(p.x, p.y)).collect();
        let first = points.first().context("Missing eraser position")?;
        // Each Create returns an owned reference. AddLines copies its input
        // immediately, while we have sole ownership of the mutable path.
        unsafe {
            if points.iter().all(|p| p.x == first.x && p.y == first.y) {
                let origin = CGPoint::new(first.x - width / 2., first.y - width / 2.);
                let rect = CGRect::new(&origin, &CGSize::new(width, width));
                return Self::created(CGPathCreateWithEllipseInRect(rect, null()));
            }
            let line = Self::created(CGPathCreateMutable())?;
            CGPathAddLines(line.0.as_ptr(), null(), points.as_ptr(), points.len());
            if area {
                return Ok(line);
            }
            Self::created(CGPathCreateCopyByStrokingPath(
                line.0.as_ptr(),
                null(),
                width,
                CGLineCap::CGLineCapRound,
                CGLineJoin::CGLineJoinRound,
                1.,
            ))
        }
    }

    pub fn subtract(&self, cut: &Self) -> Result<Self> {
        unsafe {
            Self::created(CGPathCreateCopyBySubtractingPath(
                self.0.as_ptr(),
                cut.0.as_ptr(),
                false,
            ))
        }
    }

    pub fn svg(&self) -> String {
        use CGPathElementType::*;
        let data = RefCell::new(String::new());
        self.0.apply(&|element| {
            let mut out = data.borrow_mut();
            out.push(match element.element_type {
                MoveToPoint => 'M',
                AddLineToPoint => 'L',
                AddQuadCurveToPoint => 'Q',
                AddCurveToPoint => 'C',
                CloseSubpath => 'Z',
            });
            for p in element.points() {
                let _ = write!(out, "{:.2} {:.2} ", p.x, p.y);
            }
        });
        data.into_inner()
    }
}

// A page owns all dictionaries, arrays and NUL-terminated names read
// through Core Graphics. The wrappers cannot outlive the source document.
pub(super) struct Dict<'a>(Ref, PhantomData<&'a Pdf<'a>>);
pub(super) struct Array<'a>(Ref, PhantomData<&'a Pdf<'a>>);

impl<'a> Dict<'a> {
    pub fn dict(&self, key: &CStr) -> Option<Self> {
        let mut ptr = null_mut();
        unsafe { CGPDFDictionaryGetDictionary(self.0, key.as_ptr(), &mut ptr) }
            .then_some(Self(ptr, PhantomData))
    }
    pub fn array(&self, key: &CStr) -> Option<Array<'a>> {
        let mut ptr = null_mut();
        unsafe { CGPDFDictionaryGetArray(self.0, key.as_ptr(), &mut ptr) }
            .then_some(Array(ptr, PhantomData))
    }
    pub fn name(&self, key: &CStr) -> Option<&'a [u8]> {
        let mut name = null();
        if unsafe { CGPDFDictionaryGetName(self.0, key.as_ptr(), &mut name) } && !name.is_null() {
            Some(unsafe { CStr::from_ptr(name) }.to_bytes())
        } else {
            None
        }
    }
    pub fn number(&self, key: &CStr) -> Option<f64> {
        let mut value = 0.;
        unsafe { CGPDFDictionaryGetNumber(self.0, key.as_ptr(), &mut value) }.then_some(value)
    }
    pub fn integer(&self, key: &CStr) -> Option<i64> {
        let mut value = 0;
        unsafe { CGPDFDictionaryGetInteger(self.0, key.as_ptr(), &mut value) }.then_some(value)
    }
}

impl<'a> Array<'a> {
    pub fn len(&self) -> usize {
        unsafe { CGPDFArrayGetCount(self.0) }
    }
    pub fn dict(&self, index: usize) -> Option<Dict<'a>> {
        let mut ptr = null_mut();
        unsafe { CGPDFArrayGetDictionary(self.0, index, &mut ptr) }
            .then_some(Dict(ptr, PhantomData))
    }
    pub fn array(&self, index: usize) -> Option<Self> {
        let mut ptr = null_mut();
        unsafe { CGPDFArrayGetArray(self.0, index, &mut ptr) }.then_some(Self(ptr, PhantomData))
    }
    pub fn number(&self, index: usize) -> Option<f64> {
        let mut value = 0.;
        unsafe { CGPDFArrayGetNumber(self.0, index, &mut value) }.then_some(value)
    }
}

pub(super) struct Pdf<'a> {
    ptr: NonNull<c_void>,
    _buffer: PhantomData<&'a [u8]>,
}
impl Drop for Pdf<'_> {
    fn drop(&mut self) {
        unsafe { CGPDFDocumentRelease(self.ptr.as_ptr()) }
    }
}

impl<'a> Pdf<'a> {
    pub fn open(bytes: &'a [u8]) -> Result<Self> {
        // The document retains its provider. Tie its backing bytes to the same lifetime.
        let provider = unsafe { CGDataProvider::from_slice(bytes) };
        let ptr =
            NonNull::new(unsafe { CGPDFDocumentCreateWithProvider(provider.as_ptr().cast()) })
                .context("Invalid PDF")?;
        let doc = Self {
            ptr,
            _buffer: PhantomData,
        };
        ensure!(
            unsafe { CGPDFDocumentIsUnlocked(ptr.as_ptr()) },
            "This PDF is locked"
        );
        ensure!((1..=20_000).contains(&doc.len()), "Invalid PDF page count");
        Ok(doc)
    }

    pub fn len(&self) -> usize {
        unsafe { CGPDFDocumentGetNumberOfPages(self.ptr.as_ptr()) }
    }
    fn dictionary(&self, page: Ref) -> Option<Dict<'_>> {
        let ptr = unsafe { CGPDFPageGetDictionary(page) };
        (!ptr.is_null()).then_some(Dict(ptr, PhantomData))
    }
    fn page(&self, index: usize) -> Result<Ref> {
        ensure!(index < self.len(), "Invalid original PDF page");
        let p = unsafe { CGPDFDocumentGetPage(self.ptr.as_ptr(), index + 1) };
        ensure!(!p.is_null(), "Missing PDF page");
        Ok(p)
    }

    // Match the box used by CGPDFPageGetDrawingTransform and by the PDF writer.
    fn drawing_size(page: Ref) -> Result<(f64, f64)> {
        let size = unsafe {
            CGRectIntersection(
                CGPDFPageGetBoxRect(page, MEDIA_BOX),
                CGPDFPageGetBoxRect(page, CROP_BOX),
            )
        }
        .size;
        let turn = unsafe { CGPDFPageGetRotationAngle(page) }.rem_euclid(180);
        ensure!(
            size.width > 0.
                && size.height > 0.
                && size.width <= 100_000.
                && size.height <= 100_000.
                && matches!(turn, 0 | 90),
            "Unsupported PDF dimensions"
        );
        Ok(if turn == 90 {
            (size.height, size.width)
        } else {
            (size.width, size.height)
        })
    }

    pub fn inspect(&self, index: usize, budget: &mut usize) -> Result<(f64, f64, Markup)> {
        let page = self.page(index)?;
        let (w, h) = Self::drawing_size(page)?;
        // Quartz reports the box in PDF units. Ink placement and exported
        // sheets use points, including on scans that specify a custom UserUnit.
        let Some(dict) = self.dictionary(page) else {
            return Ok((w, h, Markup::default()));
        };
        let unit = dict.number(c"UserUnit").unwrap_or(1.);
        ensure!(unit.is_finite() && unit > 0., "Invalid PDF user unit");
        let mut markup = Markup::read(dict, budget);
        if !markup.svg.is_empty() {
            let source = CGRect::new(&CGPoint::new(0., 0.), &CGSize::new(w, h));
            let t = unsafe { CGPDFPageGetDrawingTransform(page, CROP_BOX, source, 0, true) };
            markup.place(h * unit, unit, [t.a, t.b, t.c, t.d, t.tx, t.ty]);
        }
        Ok((w * unit, h * unit, markup))
    }

    pub fn draw(
        &self,
        index: usize,
        target: &mut resvg::tiny_skia::Pixmap,
        rect: [f64; 4],
    ) -> Result<()> {
        let page = self.page(index)?;
        let width = target.width() as usize;
        let height = target.height() as usize;
        let [x, y, w, h] = rect;
        let bounds = CGRect::new(&CGPoint::new(x, height as f64 - y - h), &CGSize::new(w, h));
        // Quartz centers small pages at 1:1 inside a larger rectangle. Apply
        // Retina/zoom scaling separately, keeping the CropBox and rotation intact.
        let (pw, ph) = Self::drawing_size(page)?;
        let source = CGRect::new(&CGPoint::new(0., 0.), &CGSize::new(pw, ph));
        let transform = unsafe { CGPDFPageGetDrawingTransform(page, CROP_BOX, source, 0, true) };
        // The context and its drawing operation finish before the pixmap is used again.
        let context = CGContext::create_bitmap_context(
            Some(target.data_mut().as_mut_ptr().cast()),
            width,
            height,
            8,
            width * 4,
            &CGColorSpace::create_device_rgb(),
            kCGImageAlphaPremultipliedLast,
        );
        context.clip_to_rect(bounds);
        context.translate(bounds.origin.x, bounds.origin.y);
        context.scale(w / pw, h / ph);
        context.concat_ctm(transform);
        unsafe { CGContextDrawPDFPage(context.as_ptr().cast(), page) };
        Ok(())
    }
}
