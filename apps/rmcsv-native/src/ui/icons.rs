// Optical 20-unit grid. The GPUI SVG atlas caches each shape at its displayed size.
use gpui::{AssetSource, SharedString};
use std::borrow::Cow;
pub struct Icons;
fn outline(name: &str) -> Option<&'static str> {
    Some(match name {
        "NotebookMark" => {
            "M4 2H15Q17 2 17 4V8M17 14V16Q17 18 15 18H4V2M2 6H6M2 10H6M2 14H6M10 12L16 6L18 8L12 14L9 15Z"
        }
        "Settings" => {
            "M2.5 6H6M10 6H17.5M2.5 14H10M14 14H17.5M6 6a2 2 0 1 0 4 0a2 2 0 1 0-4 0M10 14a2 2 0 1 0 4 0a2 2 0 1 0-4 0"
        }
        "Sidebar" => "M2 4H18V16H2ZM7 4V16",
        "Folder" => {
            "M1.7 5Q1.7 3.5 3.2 3.5H8L10 6H17Q18.3 6 18.3 7.5V15Q18.3 16.5 16.8 16.5H3.2Q1.7 16.5 1.7 15Z"
        }
        "FolderPlus" => "M2 16V4H8L10 6H18V9M2 16H9M14.5 11V18M11 14.5H18",
        "FileText" => "M4 2H12L16 6V18H4ZM11 2V7H16M7 11H13M7 14H12",
        "Library" => "M3 3V17M7 3V17M11 5V17M14 4L18 16",
        "Book" => "M4 2H14Q16 2 16 4V16Q16 18 14 18H4ZM7 2V18M10 6H13",
        "Bookmark" | "Bookmarked" => "M5 2.5H15V17.5L10 14L5 17.5Z",
        "Pen" => "M3 13L13.5 2.5L17.5 6.5L7 17L2.5 17.5ZM11.5 4.5L15.5 8.5M3 13L7 17",
        "BookOpen" => "M10 5Q6 2 2 4V15Q6 13 10 16Q14 13 18 15V4Q14 2 10 5V16",
        "Star" => {
            "M10 1.8L12.6 7L18.5 7.8L14.2 11.9L15.3 17.8L10 15L4.7 17.8L5.8 11.9L1.5 7.8L7.4 7Z"
        }
        "Clock" => "M18 10A8 8 0 1 1 2 10A8 8 0 1 1 18 10M10 5V10L13 12",
        "Bin" => "M3 5H17M7 5V2H13V5M5 5L6 18H14L15 5M8.4 9V14M11.6 9V14",
        "Rotate" => "M17 3V8H12M17 8A7.3 7.3 0 1 0 17 12",
        "Sync" => "M17 3V8H12M17 8A7.3 7.3 0 0 0 3 8M3 17V12H8M3 12A7.3 7.3 0 0 0 17 12",
        "Upload" => "M2 12V17H18V12M10 13V2L5 7M10 2L15 7",
        "Offline" => "M18 10A8 8 0 1 1 2 10A8 8 0 1 1 18 10M6.4 10L9 12.6L13.8 7.5",
        "Download" => "M2 12V17H18V12M10 2V13L5 8M10 13L15 8",
        "QuickOpen" => "M12 16H4Q2 16 2 14V8L9 2H12M9 2V8H2M10 10H18M14.5 6.5L18 10L14.5 13.5",
        "Search" => "M14 8.5A5.8 5.8 0 1 1 2.4 8.5A5.8 5.8 0 1 1 14 8.5M12.4 12.6L18 18",
        "Clipboard" => "M7 4H4V18H16V4H13M7 2H13V6H7ZM7 10H13M7 14H11",
        "ScreenShare" => "M6 14H2V3H18V14H14M5 18L10 12L15 18Z",
        "Ellipsis" => "M3.6 10H4.4M9.6 10H10.4M15.6 10H16.4",
        "Filter" => "M2 5H18M5 10H15M8 15H12",
        "BackArrow" => "M12.5 4L6.5 10L12.5 16",
        "ForwardArrow" => "M7.5 4L13.5 10L7.5 16",
        "ExpandArrow" => "M4 7.5L10 13.5L16 7.5",
        "ArrowUp" => "M10 17V3M4 9L10 3L16 9",
        "ArrowDown" => "M10 3V17M4 11L10 17L16 11",
        "X" => "M5 5L15 15M5 15L15 5",
        "Plus" => "M3 10H17M10 3V17",
        "Minus" => "M3 10H17",
        "Check" => "M3 10L8 15L17 5",
        "Maximize" => "M2 7V3H7M13 3H18V7M18 13V17H13M7 17H2V13",
        "Minimize" => "M7 2V7H2M18 7H13V2M13 18V13H18M2 13H7V18",
        "ArrowUndo" => "M3 10L8 5M3 10L8 15M3 10H13Q18 10 17 16",
        "ArrowRedo" => "M17 10L12 5M17 10L12 15M17 10H7Q2 10 3 16",
        "Crop" => "M5 2V15H18M2 5H15V18",
        "Sheets" => "M6 2H17V14H6ZM3 6V17H14",
        "CircleAlert" => "M18 10A8 8 0 1 1 2 10A8 8 0 1 1 18 10M10 6V10M10 13V13.4",
        _ => return None,
    })
}
impl AssetSource for Icons {
    fn load(&self, path: &str) -> gpui::Result<Option<Cow<'static, [u8]>>> {
        let fill = if path == "Bookmarked" {
            "black"
        } else {
            "none"
        };
        Ok(outline(path).map(|d| {
            let svg = format!(
                r#"<svg xmlns="http://www.w3.org/2000/svg" width="20" height="20" viewBox="0 0 20 20"><path fill="{fill}" stroke="black" stroke-width="1.55" stroke-linecap="round" stroke-linejoin="round" d="{d}"/></svg>"#
            );
            Cow::Owned(svg.into_bytes())
        }))
    }
    fn list(&self, _: &str) -> gpui::Result<Vec<SharedString>> {
        Ok(Vec::new())
    }
}
