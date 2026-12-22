use super::*;
use crate::handwriting::{Excerpt, Job, Progress, Scope};

#[derive(Default)]
pub(super) struct InkSearch {
    active: Option<(Job, Task<()>)>,
    pub progress: Progress,
}

impl InkSearch {
    pub(super) fn discard_index(&mut self) {
        self.active = None;
        self.progress = Progress {
            query: std::mem::take(&mut self.progress.query),
            partial: true,
            done: true,
            warning: Some("Index cleared. Search again to rebuild."),
            ..Default::default()
        };
    }

    pub fn update(
        &mut self,
        query: &str,
        session: &Entity<Session>,
        scope: impl FnOnce(&Session) -> Scope,
        receive: fn(&mut Workspace, Progress, &mut Cx),
        cx: &mut Cx,
    ) {
        if query.is_empty() || query.len() > 1024 {
            *self = Self::default();
            return;
        }
        if session.read(cx).storage.clearing_index() {
            return;
        }
        if (self.active.is_some() || self.progress.done) && self.progress.query == query {
            return;
        }
        self.progress = Progress {
            query: query.to_owned(),
            ..Default::default()
        };
        if let Some((job, _)) = &self.active {
            job.search(query.to_owned());
            return;
        }
        let state = session.read(cx);
        let Some(client) = state.client.clone() else {
            return;
        };
        let (job, mut results) = Job::start(
            client,
            state.ink.clone(),
            scope(state),
            query.to_owned(),
            &state.runtime,
        );
        let task = cx.spawn(async move |owner, cx| {
            while results.changed().await.is_ok() {
                let progress = results.borrow_and_update().clone();
                if owner.update(cx, |s, cx| receive(s, progress, cx)).is_err() {
                    break;
                }
            }
        });
        self.active = Some((job, task));
    }

    pub fn receive(&mut self, progress: Progress) -> bool {
        let changed = !Arc::ptr_eq(&self.progress.hits, &progress.hits);
        self.progress = progress;
        changed
    }

    pub fn busy(&self) -> bool {
        self.active.is_some() && !self.progress.done
    }

    pub fn suspend(&mut self) {
        // A finished worker still holds the book for follow-up queries.
        // Keep its results, but release the worker while the search is hidden.
        self.active = None;
    }
}

pub(super) fn highlighted(excerpt: &Excerpt, p: Palette) -> StyledText {
    StyledText::new(excerpt.text.clone()).with_highlights([(
        excerpt.emphasis.clone(),
        HighlightStyle {
            color: Some(rgb(p.accent).into()),
            font_weight: Some(FontWeight::BOLD),
            ..Default::default()
        },
    )])
}
