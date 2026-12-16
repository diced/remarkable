use super::*;
use crate::protocol::Library;

mod context;
mod destinations;
mod sheet;

pub(super) const CONTEXT_WIDTH: f32 = 234.;

pub(super) enum Overlay {
    Context(Point<Pixels>),
    Filter(Point<Pixels>),
    Settings(PanelFocus),
    Clipboard(PanelFocus),
    QuickOpen(Box<library::QuickOpen>),
    Operation(Box<EditRequest>),
}

// Keyboard focus can reach a row outside a clipped list. Track its parent
// so Save and Discard on the same issue both reveal the correct row.
#[derive(Default)]
pub(super) struct PanelFocus {
    pub storage: bool,
    #[cfg(windows)]
    pub prompt_id: Option<u64>,
    pub restore: Option<FocusHandle>,
    pub scroll: ScrollHandle,
    pub rows: Vec<FocusHandle>,
}

impl PanelFocus {
    pub fn reveal(&self, w: &Window, cx: &App) {
        if let Some(i) = self.rows.iter().position(|row| row.contains_focused(w, cx)) {
            self.scroll.scroll_to_item(i);
        }
    }
}

impl Overlay {
    pub(super) fn prepare_focus(&mut self, state: &Session, cx: &App) {
        let (panel, len) = match self {
            Self::Settings(panel) if panel.storage => (panel, 0),
            Self::Settings(panel) => (panel, state.library().map_or(0, |lib| lib.issues.len())),
            Self::Clipboard(panel) => (
                panel,
                state
                    .clipboard
                    .state
                    .as_ref()
                    .map_or(0, |s| s.devices.len()),
            ),
            _ => return,
        };
        panel.rows.resize_with(len, || cx.focus_handle());
    }
}

#[derive(Clone, Copy, PartialEq)]
pub(super) enum Operation {
    New,
    Rename,
    Trash,
    Move,
    Restore,
    Page,
}
impl Operation {
    fn labels(self) -> (&'static str, &'static str) {
        match self {
            Self::New => ("New folder", "Create"),
            Self::Rename => ("Rename", "Rename"),
            Self::Trash => ("Move to Trash?", "Move to Trash"),
            Self::Move => ("Move to", "Move"),
            Self::Restore => ("Restore to", "Restore"),
            Self::Page => ("Go to page", "Go"),
        }
    }
}

pub(super) struct EditRequest {
    op: Operation,
    source: String,
    targets: Vec<Document>,
    carried: Vec<String>,
    trash_snapshot: Option<Library>,
    destination: Option<(String, String)>,
    destinations: UniformListScrollHandle,
    searchable: bool,
    eligible: Arc<[usize]>,
    choices: Arc<[usize]>,
    cursor: Option<usize>,
    error: Option<String>,
}

fn page_index(input: &str, count: usize) -> Option<usize> {
    input
        .parse::<usize>()
        .ok()?
        .checked_sub(1)
        .filter(|&index| index < count)
}

impl EditRequest {
    const FOLDER_CHANGED: &'static str =
        "The library changed. Cancel and check the folder contents before moving it to Trash.";

    fn folder_changed(&self, catalog: &Library) -> bool {
        self.trash_snapshot
            .as_ref()
            .is_some_and(|before| !before.same_view(catalog))
    }

    fn dest_id(&self) -> Option<&str> {
        self.destination.as_ref().map(|(id, _)| id.as_str())
    }

    fn ready(&self, input: &str) -> bool {
        match self.op {
            Operation::New => !input.is_empty(),
            Operation::Rename => !input.is_empty() && input != self.targets[0].title,
            Operation::Move | Operation::Restore => self.destination.is_some(),
            Operation::Trash | Operation::Page => true,
        }
    }

    fn target_label(&self) -> String {
        if self.carried.is_empty()
            && let [doc] = &*self.targets
        {
            doc.title.clone()
        } else {
            format!("{} selected items", self.targets.len() + self.carried.len())
        }
    }

    fn changes(
        &self,
        value: String,
        library: &LibraryView,
        catalog: &Library,
    ) -> Result<Vec<Submission>> {
        // Trashing a folder also trashes children that aren't visible in this view.
        anyhow::ensure!(!self.folder_changed(catalog), Self::FOLDER_CHANGED);
        anyhow::ensure!(
            self.source == library.parent(),
            "This folder changed. Reopen the action."
        );
        if self.op == Operation::New {
            return Ok(vec![(
                Change::Folder {
                    parent: self.source.clone(),
                    name: value,
                },
                None,
            )]);
        }
        // A refresh while the sheet is open must never silently retarget a batch.
        if let Some(dest) = &self.destination
            && !dest.0.is_empty()
        {
            anyhow::ensure!(
                library
                    .index
                    .folders
                    .iter()
                    .any(|folder| folder.id == dest.0 && folder.label == dest.1)
                    && !library.selected_ancestor(&dest.0),
                "The destination changed. Choose another folder."
            );
        }
        // A folder move includes its descendants. A sync while the dialog
        // is open can detach a selected descendant or nest a former root.
        if self.op == Operation::Move {
            anyhow::ensure!(
                self.targets.len() + self.carried.len() == library.selected.len()
                    && self
                        .targets
                        .iter()
                        .all(|d| !library.selected_ancestor(&d.parent))
                    && self.carried.iter().all(|id| library.selected.contains(id)
                        && catalog
                            .find(id)
                            .is_some_and(|d| library.selected_ancestor(&d.parent))),
                "The selection changed. Reopen Move."
            );
        }
        let mut changes = Vec::with_capacity(self.targets.len());
        for old in self.targets.iter() {
            anyhow::ensure!(
                library.selected.contains(&old.id)
                    && catalog.find(&old.id).is_some_and(|d| d.parent == old.parent
                        && d.title == old.title
                        && d.trash == old.trash
                        && d.inherited_trash == old.inherited_trash),
                "The selection changed. Reopen the action."
            );
            let document = old.id.clone();
            let change = match self.op {
                Operation::Rename if value != old.title => Change::Rename {
                    document,
                    name: value.clone(),
                },
                Operation::Trash => Change::Trash { document },
                Operation::Restore => Change::Restore {
                    document,
                    parent: self.dest_id().context("Choose a folder.")?.to_owned(),
                },
                Operation::Move if self.dest_id() != Some(old.parent.as_str()) => Change::Move {
                    document,
                    parent: self.dest_id().context("Choose a folder.")?.to_owned(),
                },
                _ => continue,
            };
            changes.push((change, None));
        }
        Ok(changes)
    }
}

impl Workspace {
    pub(super) fn operation(&mut self, op: Operation, w: &mut Window, cx: &mut Cx) {
        if op == Operation::Page {
            if !self.can_go_to_page() {
                return;
            }
        } else if !self.session.read(cx).writable()
            || self.library.in_trash() && op != Operation::Restore
        {
            return;
        }
        let mut chosen = Vec::new();
        let mut carried = Vec::new();
        if !matches!(op, Operation::Page | Operation::New) {
            if op == Operation::Rename && self.library.selected.len() != 1 {
                return;
            }
            for doc in self.library.selected_rows() {
                if matches!(op, Operation::Move | Operation::Trash)
                    && self.library.selected_ancestor(&doc.parent)
                {
                    carried.push(doc.id.clone());
                } else {
                    chosen.push(doc.clone());
                }
            }
            if chosen.is_empty() {
                return;
            }
        }
        self.cancel_library_open();
        let initial = match op {
            Operation::Page => self
                .reader
                .as_ref()
                .map(|r| (r.page + 1).to_string())
                .unwrap_or_default(),
            Operation::Rename => chosen[0].title.clone(),
            _ => String::new(),
        };
        self.value.update(cx, |f, cx| {
            f.placeholder(
                if matches!(op, Operation::Move | Operation::Restore) {
                    "Find a folder"
                } else {
                    op.labels().0
                },
                cx,
            );
            f.select_text(initial, cx);
        });
        if matches!(op, Operation::New | Operation::Rename | Operation::Page) {
            w.focus(&self.value.focus_handle(cx), cx);
        } else {
            w.focus(&self.focus, cx)
        }
        self.error = None;
        let trash_snapshot = if op == Operation::Trash && chosen.iter().any(|d| d.kind == "folder")
        {
            self.session.read(cx).library().cloned()
        } else {
            None
        };
        let mut request = EditRequest {
            op,
            source: self.library.parent(),
            targets: chosen,
            carried,
            trash_snapshot,
            destination: (op == Operation::Restore).then(|| (String::new(), "My files".into())),
            destinations: UniformListScrollHandle::new(),
            searchable: false,
            eligible: Arc::default(),
            choices: Arc::default(),
            cursor: None,
            error: None,
        };
        request.update_choices(&self.library, "");
        if request.searchable {
            w.focus(&self.value.focus_handle(cx), cx);
        }
        self.overlay = Some(Overlay::Operation(Box::new(request)));
        cx.notify();
    }
    pub(super) fn confirm(&mut self, w: &mut Window, cx: &mut Cx) {
        #[cfg(windows)]
        if let Some(Overlay::Clipboard(panel)) = &self.overlay
            && let Some(id) = panel.prompt_id
            && self.value.focus_handle(cx).is_focused(w)
        {
            self.answer_clipboard(id, w, cx);
            return;
        }
        let Some(Overlay::Operation(request)) = &mut self.overlay else {
            return;
        };
        let op = request.op;
        let value = self.value.read(cx).value().trim().to_owned();
        if !request.ready(&value) {
            return;
        }
        if op == Operation::Page {
            if let Some(reader) = &self.reader
                && let Some(page) = page_index(&value, reader.doc.pages.len())
            {
                self.jump(page, cx);
                self.dismiss(w, cx);
            } else {
                w.focus(&self.value.focus_handle(cx), cx);
            }
            return;
        }
        let state = self.session.read(cx);
        let Some(lib) = state.library().filter(|_| state.writable()) else {
            request.error = Some("Wait for the library to reconnect and finish syncing.".into());
            cx.notify();
            return;
        };
        let changes = request
            .changes(value, &self.library, lib)
            .and_then(|changes| {
                state.check_capacity(changes.len())?;
                for (change, _) in &changes {
                    change.validate(true)?;
                }
                Ok(changes)
            });
        match changes {
            Ok(batch) => {
                self.error = None;
                self.dismiss(w, cx);
                if !batch.is_empty() {
                    self.send(batch, cx);
                }
            }
            Err(error) => {
                request.error = Some(error.to_string());
                cx.notify();
            }
        }
    }
}
