use super::*;
use lopdf::Stream;

thread_local! {
    pub(super) static FONT_LOADS: std::cell::Cell<usize> = const { std::cell::Cell::new(0) };
}

// The ordinary page inherits its font list. An exported sheet instead draws
// its source as a smaller Original form with its own resource dictionary.
fn sample(content: &[u8], mut page: Dictionary, form: bool) -> Result<Document> {
    let mut pdf = Pdf::with_version("1.7");
    let root = pdf.new_object_id();
    let font =
        pdf.add_object(dictionary! {"Type"=>"Font","Subtype"=>"Type1","BaseFont"=>"Helvetica"});
    let other =
        pdf.add_object(dictionary! {"Type"=>"Font","Subtype"=>"Type1","BaseFont"=>"Times-Roman"});
    let fonts = dictionary! {"Font"=>dictionary!{"F"=>font,"Other"=>other}};
    let bounds = |size: i64| Object::Array(vec![0.into(), 0.into(), size.into(), size.into()]);
    let (resources, data) = if form {
        let source = pdf.add_object(Stream::new(
            dictionary! {
                "Type"=>"XObject","Subtype"=>"Form","BBox"=>bounds(100),"Resources"=>fonts
            },
            content.to_vec(),
        ));
        (
            dictionary! {"XObject"=>dictionary!{"Original"=>source}},
            b"q 1 0 0 1 40 30 cm /Original Do Q".to_vec(),
        )
    } else {
        (fonts, content.to_vec())
    };
    let contents = pdf.add_object(Stream::new(dictionary! {}, data));
    page.set("Type", "Page");
    page.set("Parent", root);
    page.set("Contents", contents);
    let leaf = pdf.add_object(page);
    pdf.objects.insert(
        root,
        dictionary! {
            "Type"=>"Pages","Kids"=>vec![Object::Reference(leaf)],"Count"=>1,
            "MediaBox"=>bounds(200),"Resources"=>resources
        }
        .into(),
    );
    let catalog = pdf.add_object(dictionary! {"Type"=>"Catalog","Pages"=>root});
    pdf.trailer.set("Root", catalog);
    let mut bytes = Vec::new();
    pdf.save_to(&mut bytes)?;
    Document::local_pdf(bytes)
}

#[test]
fn inherited_fonts_load_once_when_used_and_visible_words_keep_their_positions() -> Result<()> {
    let stream = b"BT /F 10 Tf 20 150 Td (First) Tj 200 0 Td (Outside) Tj
        /F 10 Tf -200 -100 Td (Last) Tj ET";
    for turn in [0, 90, 180, 270] {
        let doc = sample(stream, dictionary! {"Rotate"=>turn}, false)?;
        FONT_LOADS.set(0);
        let mut found = false;
        assert!(doc.visit_page_text_with_boxes(
            || Ok(()),
            |_, text, boxes| {
                assert_eq!(text, "First  Last");
                let [a, b] = boxes else {
                    panic!("Missing text positions")
                };
                assert!(a[2] > 0. && b[3] > 0.);
                let delta = match turn {
                    0 => b[1] - a[1],
                    90 => a[0] - b[0],
                    180 => a[1] - b[1],
                    _ => b[0] - a[0],
                };
                assert!((delta - 0.5).abs() < 0.001);
                found = true;
                Ok(())
            }
        )?);
        assert!(found);
        assert_eq!(FONT_LOADS.get(), 1);
    }
    Ok(())
}

#[test]
fn original_form_uses_its_own_bounds_and_keeps_a_partial_word() -> Result<()> {
    let doc = sample(
        b"BT /F 10 Tf 95 70 Td (Partial) Tj 25 0 Td (Outside) Tj ET",
        dictionary! {},
        true,
    )?;
    let mut found = false;
    assert!(doc.visit_page_text_with_boxes(
        || Ok(()),
        |_, text, boxes| {
            assert_eq!(text, "Partial");
            assert_eq!(boxes.len(), 1);
            assert!((boxes[0][0] - 0.675).abs() < 0.001);
            assert!((boxes[0][2] - 0.025).abs() < 0.001);
            found = true;
            Ok(())
        }
    )?);
    assert!(found);
    Ok(())
}

#[test]
fn outside_words_cropped_pages_and_invisible_ocr_do_not_create_matches() -> Result<()> {
    for (data, page, complete) in [
        (
            "BT /F 10 Tf 20 -80 Td (Outside) Tj ET",
            dictionary! {},
            true,
        ),
        (
            "BT /F 10 Tf 20 30 Td 3 Tr (OCR) Tj ET",
            dictionary! {},
            false,
        ),
        (
            "BT /F 10 Tf 20 30 Td (Cropped) Tj ET",
            dictionary! {
                "CropBox"=>vec![0.into(),80.into(),200.into(),200.into()]
            },
            false,
        ),
    ] {
        let doc = sample(data.as_bytes(), page, false)?;
        assert_eq!(
            doc.visit_page_text(|| Ok(()), |_, _| panic!("Unexpected match"))?,
            complete
        );
    }
    Ok(())
}
