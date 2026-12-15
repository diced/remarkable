use super::*;
use std::{
    cell::Cell,
    io::{self, Cursor, Write},
};
use zip::{CompressionMethod, ZipWriter, write::SimpleFileOptions};

// Fail only once. Checking the token again must not turn an interruption
// into a successful open, a damaged page, or an original-only preview.
fn interrupt_at(n: usize) -> impl FnMut() -> Result<()> {
    let mut count = 0;
    move || {
        count += 1;
        if count == n {
            return Err(io::Error::from(io::ErrorKind::Interrupted).into());
        }
        Ok(())
    }
}

fn assert_interrupted<T>(result: Result<T>) {
    let error = result.err().expect("operation ignored cancellation");
    assert_eq!(
        error.downcast_ref::<io::Error>().map(io::Error::kind),
        Some(io::ErrorKind::Interrupted),
        "unexpected error: {error}"
    );
}

fn notebook() -> Files {
    Files::from([
        ("n.content".into(), br#"{"pageCount":24}"#.to_vec()),
        ("n.metadata".into(), b"{}".to_vec()),
    ])
}

fn pdf() -> Vec<u8> {
    let doc = Document::open("n", notebook()).unwrap();
    let page = OutputPage {
        doc: &doc,
        index: 0,
        crop: [0.; 4],
        note: Some(Paper::Blank),
    };
    assemble(&[page; 24], |_, _| Ok(())).unwrap().bytes
}

#[test]
fn interrupted_indexing_is_never_a_preview_error() {
    assert_interrupted(Document::local_pdf_checked(pdf(), interrupt_at(12)));
    assert_interrupted(Document::open_for_reading_checked(
        "n",
        notebook(),
        interrupt_at(12),
    ));
    let mut bad = notebook();
    bad.insert("n.content".into(), b"[".to_vec());
    let original = Document::open_for_reading_checked("n", bad, || Ok(())).unwrap();
    assert!(
        original.has_archive() && original.preview_error.is_some() && original.pages.is_empty()
    );
}

#[test]
fn large_archive_member_checks_between_chunks_and_preserves_bytes() {
    let mut zip = ZipWriter::new(Cursor::new(Vec::new()));
    let opts = SimpleFileOptions::default().compression_method(CompressionMethod::Deflated);
    zip.start_file("n.content", opts).unwrap();
    zip.write_all(b"{}").unwrap();
    zip.start_file("n/data", opts).unwrap();
    let original = vec![13; 1 << 20];
    zip.write_all(&original).unwrap();
    let data = zip.finish().unwrap().into_inner();
    assert_interrupted(export::unpack(&data, &mut interrupt_at(4)));
    let (id, files) = export::unpack(&data, &mut || Ok(())).unwrap();
    assert_eq!(id, "n");
    assert_eq!(files["n/data"], original);
}

#[test]
fn pdf_finalization_can_stop_without_additional_progress_events() {
    let doc = Document::local_pdf(pdf()).unwrap();
    let pages: Vec<_> = (0..24)
        .map(|index| OutputPage {
            doc: &doc,
            index,
            crop: [0.; 4],
            note: None,
        })
        .collect();
    let mut updates = Vec::new();
    assemble(&pages, |n, total| {
        updates.push((n, total));
        Ok(())
    })
    .unwrap();
    let expected: Vec<_> = (1..=24).map(|i| (i, 24)).chain([(24, 24); 5]).collect();
    assert_eq!(updates, expected);

    // Interrupt after multiple placements are visited in link binding,
    // then after multiple streams have been visited during compression.
    for stage in [pages.len() + 1, pages.len() + 3] {
        let callbacks = Cell::new(0);
        let mut stop = interrupt_at(3);
        let mut bytes = Vec::new();
        let result = assemble_to_checked(
            &pages,
            &mut bytes,
            usize::MAX,
            |_, _| {
                callbacks.set(callbacks.get() + 1);
                Ok(())
            },
            || {
                if callbacks.get() == stage {
                    stop()?;
                }
                Ok(())
            },
        );
        assert_interrupted(result);
        assert_eq!(callbacks.get(), stage);
        assert!(bytes.is_empty());
    }
}

#[test]
fn checked_vector_export_never_recovers_an_interruption_as_a_raster() {
    let doc = Document::open("n", notebook()).unwrap();
    let mut polls = 0;
    let result = doc
        .export_to_checked(
            Format::Pdf,
            &[0],
            "Sample",
            Cursor::new(Vec::new()),
            |_, _| Ok(()),
            || {
                polls += 1;
                Ok(())
            },
        )
        .unwrap();
    assert!(result.warnings.is_empty());
    assert!(polls > 0);
    for n in 1..=polls {
        assert_interrupted(doc.export_to_checked(
            Format::Pdf,
            &[0],
            "Sample",
            Cursor::new(Vec::new()),
            |_, _| Ok(()),
            interrupt_at(n),
        ));
    }
}

#[test]
fn single_page_zip_can_stop_while_importing_its_source() {
    let doc = Document::local_pdf(pdf()).unwrap();
    let mut updates = Vec::new();
    let mut writer = Cursor::new(Vec::new());
    let result = doc.export_to_checked(
        Format::PdfZip,
        &[0],
        "Sample",
        &mut writer,
        |n, total| {
            updates.push((n, total));
            Ok(())
        },
        interrupt_at(4),
    );
    assert_interrupted(result);
    assert_eq!(updates, [(1, 1)]);
}
