use gpui::{Window, WindowAppearance};
use serde::{Deserialize, Serialize};

#[derive(Clone, Copy, Default, PartialEq, Serialize, Deserialize)]
pub enum Appearance {
    #[default]
    System,
    Light,
    Dark,
}

#[derive(Clone, Copy)]
pub struct Palette {
    pub bg: u32,
    pub panel: u32,
    pub canvas: u32,
    pub text: u32,
    pub muted: u32,
    pub line: u32,
    pub hover: u32,
    pub segment: u32,
    pub accent: u32,
    pub secondary_accent: u32,
    pub on_accent: u32,
    pub selection: u32,
    pub warning: u32,
}

impl Appearance {
    pub fn palette(self, window: &Window) -> Palette {
        let dark = self == Self::Dark
            || self == Self::System
                && matches!(
                    window.appearance(),
                    WindowAppearance::Dark | WindowAppearance::VibrantDark
                );
        if dark {
            Palette {
                bg: 0x101216,
                panel: 0x181b21,
                canvas: 0x0a0c0f,
                text: 0xf1f3f8,
                muted: 0xa7aebc,
                line: 0x333945,
                hover: 0x272c35,
                segment: 0x464d5b,
                accent: 0x9ab0e2,
                secondary_accent: 0x61bba5,
                on_accent: 0x090d16,
                selection: 0x273958,
                warning: 0xffb5bc,
            }
        } else {
            Palette {
                bg: 0xffffff,
                panel: 0xf5f6f8,
                canvas: 0xe9ebef,
                text: 0x16181c,
                muted: 0x646b77,
                line: 0xdadee5,
                hover: 0xe9ecf1,
                segment: 0xffffff,
                accent: 0x3a538d,
                secondary_accent: 0x3c9582,
                on_accent: 0xffffff,
                selection: 0xdce6f7,
                warning: 0xa22c35,
            }
        }
    }
}
