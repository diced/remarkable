//! Pending proposals form a temporary overlay. The signed snapshot is never mutated.
use super::{Change, Document, Issue, Library, Session, changes::Pending, snapshot::Snapshot};
use anyhow::{Context, Result, ensure};
use std::collections::{BTreeMap, HashMap, HashSet};

type Documents = BTreeMap<String, Document>;

fn ancestors<'a>(docs: &'a Documents, id: &str) -> Result<Vec<&'a Document>> {
    let mut items = Vec::new();
    let mut current = docs.get(id);
    while let Some(doc) = current {
        ensure!(
            items.len() < 128 && doc.kind == "folder",
            "Invalid folder hierarchy."
        );
        items.push(doc);
        current = docs.get(&doc.parent);
    }
    Ok(items)
}

fn paths(docs: &mut Documents) -> Result<()> {
    let mut folders = HashMap::new();
    for doc in docs.values() {
        if folders.contains_key(&doc.parent) {
            continue;
        }
        let parents = ancestors(docs, &doc.parent)?;
        let trash = parents.iter().any(|p| p.trash);
        let path = parents
            .iter()
            .rev()
            .map(|p| p.title.as_str())
            .collect::<Vec<_>>()
            .join("/");
        folders.insert(doc.parent.clone(), (path, trash));
    }
    for doc in docs.values_mut() {
        let (path, trash) = &folders[&doc.parent];
        doc.folder.clone_from(path);
        doc.inherited_trash = *trash && !doc.trash;
        doc.trash |= *trash;
    }
    Ok(())
}

impl Snapshot {
    pub fn project(&self, pending: &[Pending], writable: bool) -> Result<Library> {
        let mut docs = self.docs.clone();
        let mut issues = Vec::new();
        let mut blocked = HashSet::new();
        for item in pending {
            let target = item.target();
            let existing = docs.get(&target);
            let valid = item.header.as_ref().filter(|header| {
                !item.conflict
                    && !header.depends_on.iter().any(|dep| blocked.contains(dep))
                    && (header.change.document().is_none() || existing.is_some())
                    && header.change.parent().is_none_or(|parent| {
                        parent.is_empty()
                            || (docs.contains_key(parent)
                                && ancestors(&docs, parent).is_ok_and(|parents| {
                                    parents.len() < 128
                                        && parents.iter().all(|doc| doc.id != target)
                                }))
                    })
            });
            let Some(header) = valid else {
                blocked.insert(item.id.clone());
                let change = item.header.as_ref().map(|header| &header.change);
                let pending_mcp = item.waiting_for_mcp_sync();
                let name = if pending_mcp {
                    "Pending change"
                } else {
                    change
                        .and_then(Change::name)
                        .or_else(|| existing.map(|d| d.title.as_str()))
                        .unwrap_or("Library item")
                };
                let message = if item.conflict {
                    "Could not sync this change to the tablet."
                } else if pending_mcp {
                    "Waiting for tablet sync. Review this change on the rmcsv website."
                } else if change.is_none() {
                    "Could not open this encrypted change."
                } else {
                    "Waiting for a related change."
                };
                issues.push(Issue {
                    id: item.id.clone(),
                    name: name.to_owned(),
                    message: message.into(),
                    dismissible: item.conflict,
                    original: match change {
                        Some(Change::Upload { name, format, .. }) => {
                            Some(format!("{name}.{format}"))
                        }
                        _ => None,
                    },
                });
                continue;
            };
            if header.change.document().is_none() {
                // The signed document can arrive before its queued upload is retired.
                if existing.is_some() {
                    continue;
                }
                let kind = match &header.change {
                    Change::Upload { format, .. } if format == "rmdoc" => "notebook",
                    Change::Upload { format, .. } => format,
                    _ => "folder",
                };
                docs.insert(
                    target.clone(),
                    Document {
                        id: target,
                        title: header.change.name().unwrap_or_default().to_owned(),
                        parent: header.change.parent().unwrap_or_default().to_owned(),
                        kind: kind.into(),
                        modified: header.created,
                        pending: true,
                        ..Default::default()
                    },
                );
                continue;
            }
            let doc = docs.get_mut(&target).context("Unknown pending document.")?;
            doc.pending = true;
            doc.modified = header.created.or(doc.modified);
            match &header.change {
                Change::Rename { name, .. } => doc.title.clone_from(name),
                Change::Favorite { favorite, .. } => doc.pinned = *favorite,
                Change::Trash { .. } => {
                    doc.trash = true;
                    doc.parent = "trash".into();
                }
                Change::Restore { parent, .. } => {
                    doc.trash = false;
                    doc.parent.clone_from(parent);
                }
                Change::Move { parent, .. } => doc.parent.clone_from(parent),
                _ => unreachable!(),
            }
        }
        paths(&mut docs)?;
        Ok(Library {
            revision: self.head.sequence,
            pending_count: pending.len(),
            docs: docs.into_values().collect(),
            issues: issues.into(),
            writable,
            offline: false,
        })
    }
}

impl Session {
    pub fn dependencies(&self, change: &Change) -> Result<Vec<String>> {
        let mut targets = HashSet::new();
        let mut whole_library = false;
        if let Some(id) = change.document() {
            let doc = self
                .library
                .find(id)
                .context("This item no longer exists.")?;
            if matches!(change, Change::Restore { .. }) {
                ensure!(
                    doc.trash && !doc.inherited_trash,
                    "Restore the enclosing folder first."
                );
            } else {
                ensure!(!doc.trash, "Restore this item before editing it.");
            }
            whole_library = doc.kind == "folder" && matches!(change, Change::Trash { .. });
        }
        if let Some(parent) = change.parent().filter(|p| !p.is_empty()) {
            let destination = self
                .library
                .find(parent)
                .context("Destination folder unavailable.")?;
            ensure!(
                !destination.trash && destination.kind == "folder",
                "Choose a folder outside Trash."
            );
        }
        for start in [change.document(), change.parent()].into_iter().flatten() {
            let mut cursor = self.library.find(start);
            while let Some(doc) = cursor {
                if change.parent() == Some(start) {
                    ensure!(
                        Some(doc.id.as_str()) != change.document(),
                        "A folder cannot contain itself."
                    );
                }
                if !targets.insert(doc.id.as_str()) {
                    break;
                }
                cursor = self.library.find(&doc.parent);
            }
        }
        // Folder trash checks the full membership of the visible library.
        Ok(self
            .pending
            .iter()
            .filter(|item| {
                !item.conflict
                    && item.header.is_some()
                    && (whole_library || targets.contains(item.target().as_str()))
            })
            .map(|item| item.id.clone())
            .collect())
    }
}
