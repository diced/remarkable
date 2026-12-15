use super::*;

impl Editor {
    pub(super) fn load_crop(&mut self, cx: &mut Cx) {
        self.initial_margins = self
            .draft
            .selected
            .first()
            .map(|&i| self.draft.pages[i].margins)
            .unwrap_or_default();
        self.crop_input = Ok(self.initial_margins);
        self.mixed_margins = self
            .draft
            .selected
            .iter()
            .any(|&i| self.draft.pages[i].margins != self.initial_margins);
        for (field, value) in self.margins.iter().zip(self.initial_margins) {
            field.update(cx, |input, cx| input.set(value.to_string(), cx));
        }
    }

    // Entering the Crop panel must never flatten a mixed selection's margins.
    pub(super) fn pending_crop(&self) -> bool {
        self.panel == Panel::Crop
            && !self.draft.selected.is_empty()
            && self.crop_input != Ok(self.initial_margins)
    }

    pub(super) fn parse_crop(&self, cx: &App) -> Result<Margins, &'static str> {
        let mut values = [0.; 4];
        for (value, field) in values.iter_mut().zip(&self.margins) {
            let text = field.read(cx).value().trim();
            let number = text.strip_suffix('%').unwrap_or(text).trim();
            *value = if number.contains(',') {
                number.replace(',', ".").parse::<f64>()
            } else {
                number.parse::<f64>()
            }
            .map_err(|_| "Enter a number for each margin.")?;
            if !value.is_finite() || *value < 0. {
                return Err("Margins must be zero or greater.");
            }
        }
        if values[0] + values[2] > 99.9 {
            return Err("Left and right must total 99.9% or less.");
        }
        if values[1] + values[3] > 99.9 {
            return Err("Top and bottom must total 99.9% or less.");
        }
        Ok(values)
    }

    pub(super) fn commit_crop(&mut self, cx: &mut Cx) -> Result<()> {
        if self.pending_crop() {
            self.apply_crop(false, cx)?;
            self.reveal = None;
        }
        Ok(())
    }

    pub(super) fn apply_crop(&mut self, reset: bool, cx: &mut Cx) -> Result<()> {
        if self.draft.selected.is_empty() {
            return Ok(());
        }
        let crop = if reset {
            [0.; 4]
        } else {
            self.crop_input.map_err(anyhow::Error::msg)?
        };
        if self.mixed_margins || crop != self.initial_margins {
            let mut next = self.draft.clone();
            for &i in &next.selected {
                next.pages[i].margins = crop;
            }
            self.replace(next);
        }
        self.panel = Panel::Crop;
        self.load_crop(cx);
        Ok(())
    }
}

impl Workspace {
    pub(super) fn finish_crop(&mut self, cx: &mut Cx) -> bool {
        if let Some(editor) = &mut self.editor
            && editor.commit_crop(cx).is_err()
        {
            // Invalid margins are shown next to their fields.
            cx.notify();
            return false;
        }
        self.error = None;
        true
    }
}
