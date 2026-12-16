//! Single-line text with native composition. The cursor and anchor are UTF-8
//! byte indices. Only the native text services boundary uses UTF-16.
mod native;
mod view;

use super::{Appearance, Palette};
use gpui::{prelude::*, *};
use native::byte_range;
use std::{
    ops::Range,
    time::{Duration, Instant},
};
use unicode_segmentation::{GraphemeCursor, UnicodeSegmentation};
use view::FieldLine;
use zeroize::{Zeroize, Zeroizing};

actions!(field, [Cut, Copy, Paste, DeleteToStart]);

pub fn init(cx: &mut App) {
    cx.bind_keys([
        KeyBinding::new("secondary-a", crate::SelectAll, Some("TextInput")),
        KeyBinding::new("secondary-z", crate::Undo, Some("TextInput")),
        KeyBinding::new("secondary-shift-z", crate::Redo, Some("TextInput")),
        #[cfg(target_os = "macos")]
        KeyBinding::new("cmd-backspace", DeleteToStart, Some("TextInput")),
        #[cfg(windows)]
        KeyBinding::new("ctrl-y", crate::Redo, Some("TextInput")),
        #[cfg(windows)]
        KeyBinding::new("ctrl-insert", Copy, Some("TextInput")),
        #[cfg(windows)]
        KeyBinding::new("shift-insert", Paste, Some("TextInput")),
        #[cfg(windows)]
        KeyBinding::new("shift-delete", Cut, Some("TextInput")),
        KeyBinding::new("secondary-x", Cut, Some("TextInput")),
        KeyBinding::new("secondary-c", Copy, Some("TextInput")),
        KeyBinding::new("secondary-v", Paste, Some("TextInput")),
    ]);
}

enum Edit {
    Typing,
    Mark(Range<usize>),
    Command,
}

struct Snapshot {
    text: String,
    anchor: usize,
    caret: usize,
}

#[derive(Default)]
struct History {
    undo: Vec<Snapshot>,
    redo: Vec<Snapshot>,
    typing: Option<Instant>,
}

pub struct TextInput {
    label: &'static str,
    buffer: String,
    secret: bool,
    history: Option<History>,
    scroll: Pixels,
    dragging: bool,
    appearance: Appearance,
    focus: FocusHandle,
    caret: usize,
    anchor: usize,
    composing: Option<Range<usize>>,
    line: Option<Box<FieldLine>>,
}

/// User edits only. Updating a field from its model should not trigger an edit.
pub struct Edited;
impl EventEmitter<Edited> for TextInput {}

impl Drop for TextInput {
    fn drop(&mut self) {
        self.buffer.zeroize()
    }
}

fn single_line(text: &str) -> Option<String> {
    text.contains(['\r', '\n']).then(|| {
        // A Windows line break should leave one space, just like a Unix newline.
        let mut line = String::with_capacity(text.len());
        for (index, part) in text.trim_end_matches(['\r', '\n']).lines().enumerate() {
            if index != 0 {
                line.push(' ');
            }
            line.extend(part.chars().map(|c| if c == '\r' { ' ' } else { c }));
        }
        line
    })
}

impl TextInput {
    pub fn new(
        label: &'static str,
        secret: bool,
        appearance: Appearance,
        cx: &mut Context<Self>,
    ) -> Self {
        Self {
            label,
            secret,
            history: (!secret).then(History::default),
            scroll: px(0.),
            dragging: false,
            appearance,
            buffer: String::new(),
            focus: cx.focus_handle().tab_stop(true),
            caret: 0,
            anchor: 0,
            composing: None,
            line: None,
        }
    }
    pub fn set_appearance(&mut self, value: Appearance, cx: &mut Context<Self>) {
        self.appearance = value;
        cx.notify();
    }
    pub fn placeholder(&mut self, label: &'static str, cx: &mut Context<Self>) {
        self.label = label;
        self.line = None;
        cx.notify();
    }
    pub fn value(&self) -> &str {
        &self.buffer
    }
    pub fn caret(&self) -> usize {
        self.caret
    }
    pub fn take_secret(&mut self, cx: &mut Context<Self>) -> Zeroizing<String> {
        debug_assert!(self.secret);
        let value = Zeroizing::new(std::mem::take(&mut self.buffer));
        self.set("", cx);
        value
    }
    pub fn set(&mut self, value: impl Into<String>, cx: &mut Context<Self>) {
        self.buffer.zeroize();
        self.buffer = value.into();
        if let Some(text) = single_line(&self.buffer) {
            self.buffer.zeroize();
            self.buffer = text;
        }
        if let Some(history) = &mut self.history {
            *history = History::default();
        }
        self.scroll = px(0.);
        self.dragging = false;
        self.anchor = self.buffer.len();
        self.caret = self.anchor;
        self.composing = None;
        self.line = None;
        cx.notify();
    }
    pub fn select_text(&mut self, text: String, cx: &mut Context<Self>) {
        self.set(text, cx);
        self.anchor = 0;
    }
    fn selected(&self) -> Range<usize> {
        self.anchor.min(self.caret)..self.anchor.max(self.caret)
    }
    fn selection_changed(&mut self, w: &Window, cx: &mut Context<Self>) {
        if let Some(history) = &mut self.history {
            history.typing = None;
        }
        w.notify_text_selection_changed(&self.focus);
        cx.notify();
    }
    pub(crate) fn select_all(&mut self, w: &Window, cx: &mut Context<Self>) {
        self.anchor = 0;
        self.caret = self.buffer.len();
        self.composing = None;
        self.selection_changed(w, cx);
    }
    fn changed(&mut self, w: &Window, cx: &mut Context<Self>) {
        self.line = None;
        w.notify_text_input_changed(&self.focus);
        cx.emit(Edited);
        cx.notify();
    }
    fn remember(&mut self, new_len: usize, typing: bool) {
        let Some(history) = &mut self.history else {
            return;
        };
        // Give a long page range fewer undo steps instead of disabling undo
        // for a single paste. Leave space for the current value on Redo.
        const BUDGET: usize = 512 * 1024;
        history.redo.clear();
        let continuing = history
            .typing
            .take()
            .is_some_and(|last| last.elapsed() < Duration::from_secs(1));
        history.typing = typing.then(Instant::now);
        let coalesced = self.composing.is_some() || (typing && continuing);
        let keep = new_len + if coalesced { 0 } else { self.buffer.len() };
        if keep > BUDGET {
            *history = History::default();
            return;
        }
        let mut bytes = keep + history.undo.iter().map(|s| s.text.len()).sum::<usize>();
        while (!coalesced && history.undo.len() >= 32) || bytes > BUDGET {
            bytes -= history.undo.remove(0).text.len();
        }
        if coalesced {
            return;
        }
        history.undo.push(Snapshot {
            text: self.buffer.clone(),
            anchor: self.anchor,
            caret: self.caret,
        });
    }
    fn undo(&mut self, redo: bool, w: &Window, cx: &mut Context<Self>) {
        cx.stop_propagation();
        let Some(history) = &mut self.history else {
            return;
        };
        let (from, to) = if redo {
            (&mut history.redo, &mut history.undo)
        } else {
            (&mut history.undo, &mut history.redo)
        };
        let Some(mut snapshot) = from.pop() else {
            return;
        };
        std::mem::swap(&mut self.buffer, &mut snapshot.text);
        std::mem::swap(&mut self.anchor, &mut snapshot.anchor);
        std::mem::swap(&mut self.caret, &mut snapshot.caret);
        to.push(snapshot);
        history.typing = None;
        self.composing = None;
        self.changed(w, cx);
    }
    fn input_span(&self, range: Option<Range<usize>>) -> Range<usize> {
        range
            .map(|r| byte_range(&self.buffer, r))
            .or_else(|| self.composing.clone())
            .unwrap_or_else(|| self.selected())
    }
    fn replace(
        &mut self,
        span: Range<usize>,
        text: &str,
        edit: Edit,
        w: &Window,
        cx: &mut Context<Self>,
    ) {
        let clean = single_line(text).map(Zeroizing::new);
        let text = clean.as_ref().map_or(text, |s| s.as_str());
        let changed = &self.buffer[span.clone()] != text;
        let new_len = self.buffer.len() - span.len() + text.len();
        if self.secret && changed {
            // Replacing in place can leave deleted characters in unused capacity.
            let mut next = String::with_capacity(new_len);
            next.push_str(&self.buffer[..span.start]);
            next.push_str(text);
            next.push_str(&self.buffer[span.end..]);
            self.buffer.zeroize();
            self.buffer = next;
        } else if changed || (matches!(edit, Edit::Mark(_)) && self.composing.is_none()) {
            let typing = matches!(edit, Edit::Typing)
                && self.composing.is_none()
                && span == self.selected()
                && text.chars().take(2).count() == 1
                && !text.starts_with(char::is_whitespace);
            self.remember(new_len, typing);
            self.buffer.replace_range(span.clone(), text);
        }
        let end = span.start + text.len();
        self.composing = None;
        if let Edit::Mark(selection) = edit
            && !text.is_empty()
        {
            self.composing = Some(span.start..end);
            let selected = byte_range(text, selection);
            self.anchor = span.start + selected.start;
            self.caret = span.start + selected.end;
        } else {
            self.caret = end;
            self.anchor = end;
        }
        if changed {
            self.changed(w, cx);
        } else {
            self.selection_changed(w, cx);
        }
    }
    fn delete_to(&mut self, to: usize, w: &Window, cx: &mut Context<Self>) {
        let span = if self.anchor == self.caret {
            self.caret.min(to)..self.caret.max(to)
        } else {
            self.selected()
        };
        if !span.is_empty() {
            self.replace(span, "", Edit::Command, w, cx);
        }
    }
    fn copy_selection(&self, cx: &mut App) {
        if !self.secret && self.caret != self.anchor {
            cx.write_to_clipboard(ClipboardItem::new_string(
                self.buffer[self.selected()].to_owned(),
            ));
        }
    }
    fn adjacent(&self, left: bool, word: bool) -> usize {
        let fallback = if left { 0 } else { self.buffer.len() };
        if word {
            if self.secret {
                return fallback;
            }
            // Traverse from the caret, even near the end of a long page list.
            if left {
                return self.buffer[..self.caret]
                    .unicode_word_indices()
                    .next_back()
                    .map_or(0, |(i, _)| i);
            }
            let mut words = self.buffer[self.caret..].unicode_word_indices();
            // Windows visits the next word start, Mac the next word end.
            return if cfg!(windows) {
                words
                    .find(|(i, _)| *i != 0)
                    .map_or(fallback, |(i, _)| self.caret + i)
            } else {
                words
                    .next()
                    .map_or(fallback, |(i, word)| self.caret + i + word.len())
            };
        }
        let mut cursor = GraphemeCursor::new(self.caret, self.buffer.len(), true);
        let step = if left {
            cursor.prev_boundary(&self.buffer, 0)
        } else {
            cursor.next_boundary(&self.buffer, 0)
        };
        step.ok().flatten().unwrap_or(fallback)
    }
    fn on_key(&mut self, e: &KeyDownEvent, w: &mut Window, cx: &mut Context<Self>) {
        let modifiers = e.keystroke.modifiers;
        if cfg!(windows) && (modifiers.alt || modifiers.platform) {
            return;
        }
        let mut key = e.keystroke.key.as_str();
        if cfg!(target_os = "macos") && modifiers.control && !modifiers.platform && !modifiers.alt {
            key = match key {
                "a" => "home",
                "e" => "end",
                "b" => "left",
                "f" => "right",
                "h" => "backspace",
                "d" => "delete",
                _ => key,
            };
        }
        let left = match key {
            "left" | "home" | "backspace" => true,
            "right" | "end" | "delete" => false,
            _ => return,
        };
        let deleting = matches!(key, "backspace" | "delete");
        let word = if cfg!(windows) {
            modifiers.control
        } else {
            modifiers.alt
        };
        let to = if modifiers.platform || matches!(key, "home" | "end") {
            if left { 0 } else { self.buffer.len() }
        } else if !deleting && !modifiers.shift && !word && self.caret != self.anchor {
            if left {
                self.selected().start
            } else {
                self.selected().end
            }
        } else {
            self.adjacent(left, word)
        };
        if deleting {
            self.delete_to(to, w, cx);
        } else {
            self.caret = to;
            if !modifiers.shift {
                self.anchor = to;
            }
            self.composing = None;
            self.selection_changed(w, cx);
        }
        cx.stop_propagation();
    }
}
