//! Prepare Finder-style ordering once per library, off the window thread.
//! Keep the index paired with its source so concurrent refreshes and edits
//! can never apply row offsets to a different snapshot.
use crate::protocol::{Document, Library};
use anyhow::{Context as _, Result};
use std::{collections::HashMap, sync::Arc};
use unicode_normalization::UnicodeNormalization;

#[derive(Clone, Default)]
pub struct Catalog {
    pub source: Library,
    pub index: Arc<Index>,
    // Distinguish changes to the rows from changes to sort order. The
    // protocol needs the exact original source allocation for write checks.
    rows_id: Arc<()>,
}

pub struct Folder {
    pub id: String,
    pub label: String,
    pub search: String,
}

// File names from different systems can use composed or decomposed accents.
pub fn search_text(value: &str) -> String {
    if value.is_ascii() {
        value.to_ascii_lowercase()
    } else {
        value.nfc().collect::<String>().to_lowercase()
    }
}

pub struct Label {
    pub text: Box<str>,
    title_end: usize,
}

impl Label {
    fn new(doc: &Document) -> Self {
        let mut text = search_text(&doc.title);
        let title_end = text.len();
        if !doc.folder.is_empty() {
            text.push(' ');
            text.push_str(&search_text(&doc.folder));
        }
        Self {
            text: text.into_boxed_str(),
            title_end,
        }
    }

    pub fn title(&self) -> &str {
        &self.text[..self.title_end]
    }
}

#[derive(Default)]
pub struct Index {
    pub by_name: Vec<usize>,
    pub name_rank: Vec<usize>,
    pub documents: Arc<[usize]>,
    pub folder_index: HashMap<String, usize>,
    children: HashMap<Option<usize>, Vec<usize>>,
    pub folders: Arc<[Folder]>,
    pub labels: Vec<Label>,
}

impl Catalog {
    pub(super) fn same_rows(&self, other: &Self) -> bool {
        Arc::ptr_eq(&self.rows_id, &other.rows_id)
    }

    pub async fn prepare(previous: Option<Self>, source: Library) -> Result<Self> {
        let old = previous.unwrap_or_default();
        if Arc::ptr_eq(&old.source.docs, &source.docs) {
            return Ok(Self { source, ..old });
        }
        tokio::task::spawn_blocking(move || {
            let docs = &source.docs;
            if old.source.docs == *docs {
                return Self { source, ..old };
            }
            let index = if same_index(&old.source.docs, docs) {
                old.index
            } else {
                let build = || Arc::new(Index::build(&old, docs));
                // Tokio workers don't inherit an AppKit event autorelease pool.
                #[cfg(target_os = "macos")]
                let index = objc2::rc::autoreleasepool(|_| build());
                #[cfg(not(target_os = "macos"))]
                let index = build();
                index
            };
            Self {
                source,
                index,
                rows_id: Arc::new(()),
            }
        })
        .await
        .context("Could not organize the library")
    }
}

fn same_index(old: &[Document], new: &[Document]) -> bool {
    old.len() == new.len()
        && old.iter().zip(new).all(|(a, b)| {
            a.id == b.id
                && a.title == b.title
                && a.parent == b.parent
                && a.folder == b.folder
                && a.kind == b.kind
                && a.trash == b.trash
                && a.inherited_trash == b.inherited_trash
        })
}

impl Index {
    pub fn children(&self, parent: Option<usize>) -> &[usize] {
        self.children.get(&parent).map_or(&[], Vec::as_slice)
    }

    fn build(previous: &Catalog, docs: &[Document]) -> Self {
        let by_name = name_order(previous, docs);
        let documents = by_name
            .iter()
            .copied()
            .filter(|&i| {
                let doc = &docs[i];
                doc.kind != "folder" && !doc.trash && !doc.inherited_trash
            })
            .collect();
        let folder_index: HashMap<_, _> = docs
            .iter()
            .enumerate()
            .filter(|(_, d)| d.kind == "folder")
            .map(|(i, d)| (d.id.clone(), i))
            .collect();
        // Direct children inherit the same name ordering as global search.
        // A file trashed separately from its parent belongs at the Trash root.
        let mut children = HashMap::new();
        let mut name_rank = vec![0; docs.len()];
        for (rank, &i) in by_name.iter().enumerate() {
            name_rank[i] = rank;
            let doc = &docs[i];
            let parent = folder_index
                .get(&doc.parent)
                .copied()
                .filter(|&j| docs[j].trash == doc.trash);
            children.entry(parent).or_insert_with(Vec::new).push(i);
        }
        // The Move sheet cares only about visible folder identities and paths.
        let folders = if !previous.index.folders.is_empty()
            && folder_keys(&previous.source.docs).eq(folder_keys(docs))
        {
            previous.index.folders.clone()
        } else {
            let root = (String::new(), "My files".to_owned());
            std::iter::once(root)
                .chain(destinations(docs))
                .map(|(id, label)| Folder {
                    id,
                    search: search_text(&label),
                    label,
                })
                .collect()
        };
        let labels = docs.iter().map(Label::new).collect();
        Self {
            by_name,
            name_rank,
            documents,
            folder_index,
            children,
            folders,
            labels,
        }
    }
}

#[cfg(target_os = "macos")]
use objc2_foundation::NSString;

fn sorted_names<T: Ord>(items: impl Iterator<Item = T>, label: impl Fn(&T) -> &str) -> Vec<T> {
    #[cfg(target_os = "macos")]
    let key = NSString::from_str;
    #[cfg(not(target_os = "macos"))]
    let key = search_text;
    let mut entries: Vec<_> = items.map(|item| (key(label(&item)), item)).collect();
    #[cfg(target_os = "macos")]
    entries.sort_by(|(a, x), (b, y)| {
        std::cmp::Ordering::from(a.localizedStandardCompare(b)).then_with(|| x.cmp(y))
    });
    #[cfg(not(target_os = "macos"))]
    entries.sort();
    entries.into_iter().map(|(_, item)| item).collect()
}

fn visible_folders(docs: &[Document]) -> impl Iterator<Item = &Document> {
    docs.iter()
        .filter(|d| d.kind == "folder" && !d.trash && !d.inherited_trash)
}

fn folder_keys(docs: &[Document]) -> impl Iterator<Item = (&str, &str, &str)> {
    visible_folders(docs).map(|d| (d.id.as_str(), d.folder.as_str(), d.title.as_str()))
}

// A real folder can be named "My files", or even match a disambiguated
// path. Reserve literal paths first so no generated name hides another one.
fn destinations(docs: &[Document]) -> Vec<(String, String)> {
    let mut folders = sorted_names(
        visible_folders(docs).map(|d| {
            let mut label = path(d);
            if label == "My files" || label.starts_with("My files / ") {
                label.insert_str(0, "My files / ");
            }
            (d.id.clone(), label)
        }),
        |(_, name)| name,
    );
    let mut counts = HashMap::new();
    for (_, name) in &folders {
        counts.entry(name.as_str()).or_insert((0, 0)).0 += 1;
    }
    if counts.len() == folders.len() {
        return folders;
    }
    let mut replacements = Vec::new();
    for (index, (_, name)) in folders.iter().enumerate() {
        let (total, next) = counts.get_mut(name.as_str()).unwrap();
        if *total > 1 {
            *next += 1;
            let mut label = format!("{next} of {total} · {name}");
            while counts.contains_key(label.as_str()) {
                label.insert_str(0, "· ");
            }
            replacements.push((index, label));
        }
    }
    for (index, label) in replacements {
        folders[index].1 = label;
    }
    folders
}

fn name_order(old: &Catalog, docs: &[Document]) -> Vec<usize> {
    let sort = |indices: Vec<usize>| {
        sorted_names(
            indices.into_iter().map(|i| (i, &docs[i].title)),
            |(_, name)| name,
        )
        .into_iter()
        .map(|(i, _)| i)
        .collect()
    };
    if old.source.docs.is_empty() {
        return sort((0..docs.len()).collect());
    }
    // Both projections are in document ID order. Preserve Finder order for
    // unchanged names and use the new ID order to break ties on equal titles.
    let before = &old.source.docs;
    let mut previous = 0;
    let mut remap = vec![None; before.len()];
    let mut changed = Vec::new();
    for (index, doc) in docs.iter().enumerate() {
        while before.get(previous).is_some_and(|d| d.id < doc.id) {
            previous += 1;
        }
        if before
            .get(previous)
            .is_some_and(|d| d.id == doc.id && d.title == doc.title)
        {
            remap[previous] = Some(index);
            previous += 1;
        } else {
            changed.push(index);
        }
    }
    let mut order = Vec::with_capacity(docs.len());
    order.extend(old.index.by_name.iter().filter_map(|&i| remap[i]));
    if changed.is_empty() {
        return order;
    }
    // For a few additions or renames a binary search avoids converting and
    // comparing every title. Bound the cost of shifting entries for big imports.
    #[cfg(target_os = "macos")]
    if changed.len() <= 32 {
        for i in changed {
            let title = NSString::from_str(&docs[i].title);
            let position = order.partition_point(|&j| {
                let other = NSString::from_str(&docs[j].title);
                std::cmp::Ordering::from(other.localizedStandardCompare(&title))
                    .then_with(|| j.cmp(&i))
                    .is_lt()
            });
            order.insert(position, i);
        }
        return order;
    }
    order.extend(changed);
    sort(order)
}

pub fn path(doc: &Document) -> String {
    if doc.folder.is_empty() {
        doc.title.clone()
    } else {
        format!("{} / {}", doc.folder.replace('/', " / "), doc.title)
    }
}
