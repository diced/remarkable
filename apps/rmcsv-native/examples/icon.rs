// Render the app icon at each native size, including the Retina variants.
use anyhow::{Context, Result};
use resvg::{
    tiny_skia::{Pixmap, Transform},
    usvg::Tree,
};

fn main() -> Result<()> {
    let dir = std::env::args_os()
        .nth(1)
        .context("Expected an iconset folder")?;
    let tree = Tree::from_data(include_bytes!("../assets/Icon.svg"), &Default::default())?;
    for size in [16, 32, 128, 256, 512] {
        for (factor, suffix) in [(1, ""), (2, "@2x")] {
            let dim = size * factor;
            let scale = dim as f32 / tree.size().width();
            let mut pixels = Pixmap::new(dim, dim).context("Invalid icon size")?;
            resvg::render(
                &tree,
                Transform::from_scale(scale, scale),
                &mut pixels.as_mut(),
            );
            let name = format!("icon_{size}x{size}{suffix}.png");
            pixels.save_png(std::path::Path::new(&dir).join(name))?;
        }
    }
    Ok(())
}
