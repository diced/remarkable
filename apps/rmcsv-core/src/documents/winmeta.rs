//! Read geometry, markup and page order with the same parser used for PDF
//! export. Only the measured pages and their bounded overlays survive open.
use super::{
    markup::{Markup, Reader},
    pdf::PageBox,
};
use anyhow::{Context, Result, ensure};
use kurbo::Rect;
use lopdf::{Dictionary, Document, Object, ObjectId};
use std::ffi::CStr;

pub(super) struct Pdf {
    doc: Document,
    pages: Vec<ObjectId>,
}

impl Pdf {
    pub fn open(bytes: &[u8]) -> Result<Self> {
        let doc = Document::load_mem(bytes)?;
        ensure!(!doc.is_encrypted(), "This PDF is locked");
        ensure!(doc.objects.len() <= 1_000_000, "Oversized PDF object table");
        let pages: Vec<_> = doc.page_iter().take(20_001).collect();
        ensure!(
            (1..=20_000).contains(&pages.len()),
            "Invalid PDF page count"
        );
        Ok(Self { doc, pages })
    }

    pub fn len(&self) -> usize {
        self.pages.len()
    }

    pub fn catalog(&self) -> Option<Dict<'_>> {
        Some(Dict(&self.doc, self.doc.catalog().ok()?))
    }

    pub fn inspect(&self, index: usize, reader: &mut Reader<'_>) -> Result<(f64, f64, Markup)> {
        let page = *self.pages.get(index).context("Invalid original PDF page")?;
        let geometry = PageBox::read(&self.doc, page)?;
        let dict = Dict(&self.doc, self.doc.get_dictionary(page)?);
        let unit = dict.number(c"UserUnit").unwrap_or(1.);
        ensure!(unit.is_finite() && unit > 0., "Invalid PDF user unit");
        let (w, h) = (geometry.bounds.width(), geometry.bounds.height());
        ensure!(w <= 100_000. && h <= 100_000., "Unsupported PDF dimensions");
        let (w, h) = match geometry.turn {
            0 | 180 => (w * unit, h * unit),
            90 | 270 => (h * unit, w * unit),
            _ => anyhow::bail!("Unsupported PDF rotation"),
        };
        let mut marks = Markup::read(dict, reader);
        if !marks.svg.is_empty() {
            let matrix = geometry.placement(Rect::new(0., 0., w, h));
            marks.place(h, 1., matrix.as_coeffs());
        }
        Ok((w, h, marks))
    }
}

pub(super) struct Dict<'a>(&'a Document, &'a Dictionary);
pub(super) struct Array<'a>(&'a Document, &'a [Object]);

impl<'a> Dict<'a> {
    pub fn has(&self, key: &CStr) -> bool {
        self.1.has(key.to_bytes())
    }
    pub fn identity(&self) -> usize {
        std::ptr::from_ref(self.1).addr()
    }
    fn get(&self, key: &CStr) -> Option<&'a Object> {
        self.1.get_deref(key.to_bytes(), self.0).ok()
    }
    pub fn dict(&self, key: &CStr) -> Option<Self> {
        Some(Self(self.0, self.get(key)?.as_dict().ok()?))
    }
    pub fn array(&self, key: &CStr) -> Option<Array<'a>> {
        Some(Array(self.0, self.get(key)?.as_array().ok()?))
    }
    pub fn name(&self, key: &CStr) -> Option<&'a [u8]> {
        self.get(key)?.as_name().ok()
    }
    pub fn number(&self, key: &CStr) -> Option<f64> {
        self.get(key)?.as_float_f64().ok()
    }
    pub fn integer(&self, key: &CStr) -> Option<i64> {
        self.get(key)?.as_i64().ok()
    }
}

impl<'a> Array<'a> {
    fn get(&self, index: usize) -> Option<&'a Object> {
        Some(self.0.dereference(self.1.get(index)?).ok()?.1)
    }
    pub fn len(&self) -> usize {
        self.1.len()
    }
    pub fn dict(&self, index: usize) -> Option<Dict<'a>> {
        Some(Dict(self.0, self.get(index)?.as_dict().ok()?))
    }
    pub fn array(&self, index: usize) -> Option<Self> {
        Some(Self(self.0, self.get(index)?.as_array().ok()?))
    }
    pub fn number(&self, index: usize) -> Option<f64> {
        self.get(index)?.as_float_f64().ok()
    }
}
