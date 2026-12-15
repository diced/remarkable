use std::{ops::Range, sync::Arc};

use anyhow::{Result, bail, ensure};
use image::RgbaImage;
use zlib_rs::{InflateFlush, ReturnCode, c_api::z_stream, inflate};

const MAX_PIXELS: usize = 8 * 1024 * 1024;
const HEADER_ALLOWANCE: usize = 256 * 1024;
const MAX_FRAME: usize = MAX_PIXELS * 2 + HEADER_ALLOWANCE;
const HEADER: usize = 7;
const TILE: usize = 256;

#[derive(Clone)]
pub struct Tile {
    pub x: usize,
    pub y: usize,
    pub image: Arc<RgbaImage>,
}

#[derive(Clone)]
pub struct Display {
    pub width: usize,
    pub height: usize,
    pub tiles: Arc<Vec<Tile>>,
    pub pen: Option<(usize, usize)>,
}

fn valid_size(w: usize, h: usize) -> Result<()> {
    ensure!((1..=8192).contains(&w) && (1..=8192).contains(&h) && w * h <= MAX_PIXELS);
    Ok(())
}

fn short(data: &[u8]) -> usize {
    u16::from_be_bytes([data[0], data[1]]) as usize
}

fn long(data: &[u8]) -> usize {
    u32::from_be_bytes([data[0], data[1], data[2], data[3]]) as usize
}

// A native update can end inside a non-final DEFLATE block. Only the low-level
// zlib interface exposes data_type's final-block flag. Require the checksum if set.
fn unpack(data: &[u8], scratch: &mut [u8], count: usize) -> Result<Option<usize>> {
    let mut raw = z_stream {
        next_in: data.as_ptr(),
        avail_in: data.len().try_into()?,
        next_out: scratch.as_mut_ptr(),
        avail_out: scratch.len().try_into()?,
        ..Default::default()
    };
    ensure!(inflate::init(&mut raw, Default::default()) == ReturnCode::Ok);
    // SAFETY: init succeeded, both buffers outlive this call, the two lengths
    // are checked above, and we release the initialized stream exactly once.
    let status = unsafe {
        let stream =
            inflate::InflateStream::from_stream_mut(&mut raw).expect("initialized inflater");
        let status = inflate::inflate(stream, InflateFlush::NoFlush);
        inflate::end(stream);
        status
    };
    if raw.avail_out == 0 && matches!(status, ReturnCode::Ok | ReturnCode::StreamEnd) {
        return Ok(None);
    }
    ensure!(raw.avail_in == 0 && raw.avail_out != 0);
    ensure!(
        status == ReturnCode::StreamEnd
            || (status == ReturnCode::Ok && count > 0 && raw.data_type & 64 == 0)
    );
    Ok(Some(raw.total_out as usize))
}

#[derive(Default)]
pub(super) struct Decoder {
    compressed: Vec<u8>,
    scratch: Vec<u8>,
    canvas: Canvas,
    pen: Option<(usize, usize)>,
    orientation: usize,
}

impl Decoder {
    pub fn buffered_bytes(&self) -> usize {
        self.compressed.len()
    }

    // A hidden window may have received a complete RGB565 frame without
    // creating any presentation tiles. Only the stream determines readiness.
    pub fn has_frame(&self) -> bool {
        self.canvas.pending || !self.canvas.tiles.is_empty()
    }

    pub fn awaiting_frame(&self) -> bool {
        !self.compressed.is_empty() || !self.has_frame()
    }

    /// Both transports preserve native message boundaries, but a single tile
    /// update can span multiple messages, including a split seven-byte header.
    pub fn receive(&mut self, data: &[u8]) -> Result<bool> {
        let Some(&kind) = data.first() else {
            return Ok(false);
        };
        if kind == 0 || !self.compressed.is_empty() {
            ensure!(self.compressed.len() + data.len() <= MAX_FRAME + HEADER);
            self.compressed.extend_from_slice(data);
            if self.compressed.len() < HEADER {
                return Ok(false);
            }
            let size = long(&self.compressed[3..]);
            ensure!((1..=MAX_FRAME).contains(&size) && self.compressed.len() <= size + HEADER);
            if self.compressed.len() != size + HEADER {
                return Ok(false);
            }
            return tokio::task::block_in_place(|| self.decode());
        }
        self.control(kind, data)
    }

    fn decode(&mut self) -> Result<bool> {
        ensure!(self.canvas.width > 0);
        let count = short(&self.compressed[1..]);
        // A normal update never exceeds one screen plus rectangle headers.
        // Leave a spare byte for zlib to confirm the end of the stream.
        let expected = self.canvas.width * self.canvas.height * 2 + HEADER_ALLOWANCE + 1;
        if self.scratch.len() < expected {
            self.scratch = vec![0; expected];
        }
        let payload = &self.compressed[HEADER..];
        let mut decoded = loop {
            if let Some(len) = unpack(payload, &mut self.scratch, count)? {
                break &self.scratch[..len];
            }
            // A resize or overlapping rectangles may need more space.
            ensure!(self.scratch.len() <= MAX_FRAME);
            self.scratch = vec![0; MAX_FRAME + 1];
        };
        self.compressed.clear();
        for i in 0..count {
            ensure!(decoded.len() >= 12);
            let (x, y) = (short(decoded), short(&decoded[2..]));
            let (w, h) = (short(&decoded[4..]), short(&decoded[6..]));
            let bytes = long(&decoded[8..]);
            valid_size(w, h)?;
            ensure!(bytes == 2 * w * h && decoded.len() >= 12 + bytes);
            if i == 0 && x == 0 && y == 0 && (w > self.canvas.width || h > self.canvas.height) {
                self.canvas = Canvas::new(w, h);
                self.pen = None;
            }
            self.canvas.update(x, y, w, h, &decoded[12..12 + bytes])?;
            decoded = &decoded[12 + bytes..];
        }
        ensure!(decoded.is_empty());
        Ok(count > 0 && self.canvas.pending)
    }

    fn control(&mut self, kind: u8, data: &[u8]) -> Result<bool> {
        match kind {
            104 => {
                ensure!(data.len() >= 7);
                let (w, h) = (short(&data[3..]), short(&data[5..]));
                valid_size(w, h)?;
                if (w, h) == (self.canvas.width, self.canvas.height) {
                    return Ok(false);
                }
                self.canvas = Canvas::new(w, h);
                self.pen = None;
            }
            100 => {
                ensure!(data.len() >= 5);
                let (x, y) = (short(&data[1..]), short(&data[3..]));
                let pen = ((x != 0 || y != 0) && x < self.canvas.width && y < self.canvas.height)
                    .then_some((x, y));
                if self.pen == pen {
                    return Ok(false);
                }
                self.pen = pen;
            }
            101 => bail!("The tablet ended Screen Share"),
            102 => {
                ensure!(data.len() >= 5);
                let orientation = (360 - long(&data[1..]) % 360) % 360 / 90;
                if orientation == self.orientation {
                    return Ok(false);
                }
                self.orientation = orientation;
            }
            _ => return Ok(false),
        }
        Ok(true)
    }

    pub fn display(&mut self, manual: u8) -> Option<Display> {
        self.has_frame().then(|| {
            self.canvas
                .present((self.orientation + manual as usize) % 4, self.pen)
        })
    }
}

// Compare each update with the tablet's compact RGB565 backing store.
// Convert only changed tiles to BGRA and reuse all other textures.
#[derive(Default)]
struct Canvas {
    width: usize,
    height: usize,
    pixels: Vec<u8>,
    // A narrow stroke only requires converting the affected rows of its tiles.
    dirty: Vec<Range<usize>>,
    pending: bool,
    tiles: Arc<Vec<Tile>>,
    turn: usize,
}

impl Canvas {
    fn new(width: usize, height: usize) -> Self {
        Self {
            width,
            height,
            pixels: vec![255; width * height * 2],
            dirty: vec![0..0; width.div_ceil(TILE) * height.div_ceil(TILE)],
            ..Self::default()
        }
    }

    fn update(&mut self, x: usize, y: usize, w: usize, h: usize, bytes: &[u8]) -> Result<()> {
        ensure!(x + w <= self.width && y + h <= self.height);
        // Until first presentation every tile needs conversion anyway, even
        // on an entirely white page. Avoid computing individual dirty rows.
        let initial = self.tiles.is_empty();
        self.pending |= initial;
        for (row, src) in bytes.chunks_exact(w * 2).enumerate() {
            let start = ((y + row) * self.width + x) * 2;
            let dest = &mut self.pixels[start..start + w * 2];
            if initial {
                dest.copy_from_slice(src);
                continue;
            }
            if src == dest {
                continue;
            }
            self.pending = true;
            let tile_row = (y + row) / TILE * self.width.div_ceil(TILE);
            let mut from = 0;
            for col in x / TILE..(x + w).div_ceil(TILE) {
                let end = ((col + 1) * TILE - x).min(w) * 2;
                if src[from..end] != dest[from..end] {
                    let rows = &mut self.dirty[tile_row + col];
                    let line = y + row;
                    if Range::is_empty(rows) {
                        *rows = line..line + 1;
                    } else {
                        rows.start = rows.start.min(line);
                        rows.end = rows.end.max(line + 1);
                    }
                }
                from = end;
            }
            dest.copy_from_slice(src);
        }
        Ok(())
    }

    fn position(&self, x: usize, y: usize, w: usize, h: usize) -> (usize, usize) {
        match self.turn {
            1 => (self.height - y - h, x),
            2 => (self.width - x - w, self.height - y - h),
            3 => (y, self.width - x - w),
            _ => (x, y),
        }
    }

    fn tile(&self, index: usize, changed: Option<Range<usize>>) -> Tile {
        let cols = self.width.div_ceil(TILE);
        let (x, y) = (index % cols * TILE, index / cols * TILE);
        let (w, h) = (TILE.min(self.width - x), TILE.min(self.height - y));
        let (left, top) = self.position(x, y, w, h);
        let (width, height) = if self.turn % 2 == 1 { (h, w) } else { (w, h) };
        let rows = changed.unwrap_or(y..y + h);
        let mut image = if rows.len() == h {
            RgbaImage::new(width as u32, height as u32)
        } else {
            self.tiles[index].image.as_ref().clone()
        };
        let dest = image.as_mut().as_chunks_mut::<4>().0;
        // Write directly into the display orientation. Rotating a full tile
        // for a tiny stroke would dominate the cost of applying the patch.
        for line in rows {
            let start = (line * self.width + x) * 2;
            let src = self.pixels[start..start + w * 2].as_chunks::<2>().0;
            let (dx, dy) = self.position(x, line, 1, 1);
            let offset = (dy - top) * width + dx - left;
            match self.turn {
                1 => {
                    for (i, &pair) in src.iter().enumerate() {
                        dest[offset + i * width] = bgra(pair);
                    }
                }
                2 => {
                    for (&pair, pixel) in src.iter().zip(dest[..=offset].iter_mut().rev()) {
                        *pixel = bgra(pair);
                    }
                }
                3 => {
                    for (i, &pair) in src.iter().enumerate() {
                        dest[offset - i * width] = bgra(pair);
                    }
                }
                _ => {
                    for (&pair, pixel) in src.iter().zip(&mut dest[offset..]) {
                        *pixel = bgra(pair);
                    }
                }
            }
        }
        Tile {
            x: left,
            y: top,
            image: Arc::new(image),
        }
    }

    fn present(&mut self, turn: usize, pen: Option<(usize, usize)>) -> Display {
        if self.tiles.is_empty() || self.turn != turn {
            self.turn = turn;
            self.tiles = tokio::task::block_in_place(|| {
                Arc::new((0..self.dirty.len()).map(|i| self.tile(i, None)).collect())
            });
        } else if self.pending {
            for (index, rows) in self.dirty.iter().enumerate() {
                if !rows.is_empty() {
                    let tile = self.tile(index, Some(rows.clone()));
                    Arc::make_mut(&mut self.tiles)[index] = tile;
                }
            }
        }
        if self.pending {
            self.dirty.fill(0..0);
            self.pending = false;
        }
        let (width, height) = if turn % 2 == 1 {
            (self.height, self.width)
        } else {
            (self.width, self.height)
        };
        Display {
            width,
            height,
            tiles: self.tiles.clone(),
            pen: pen.map(|(x, y)| self.position(x, y, 1, 1)),
        }
    }
}

fn bgra(pair: [u8; 2]) -> [u8; 4] {
    let word = u16::from_le_bytes(pair);
    let (b, g, r) = (
        (word & 31) as u8,
        ((word >> 5) & 63) as u8,
        (word >> 11) as u8,
    );
    [b << 3 | b >> 2, g << 2 | g >> 4, r << 3 | r >> 2, 255]
}

#[cfg(test)]
mod tests {
    use super::*;
    use flate2::{Compression, write::ZlibEncoder};
    use std::io::Write;

    const SIZE: [u8; 7] = [104, 0, 0, 1, 4, 1, 2]; // 260 × 258, four unequal tiles
    const WHITE: u16 = 0xffff;
    const RED: u16 = 0xf800;
    const GREEN: u16 = 0x07e0;
    const BLUE: u16 = 0x001f;

    fn packet(rectangles: &[([u16; 4], &[u16])]) -> Vec<u8> {
        let mut z = ZlibEncoder::new(Vec::new(), Compression::fast());
        for (rect, pixels) in rectangles {
            for field in rect {
                z.write_all(&field.to_be_bytes()).unwrap();
            }
            z.write_all(&(pixels.len() as u32 * 2).to_be_bytes())
                .unwrap();
            for pixel in *pixels {
                z.write_all(&pixel.to_le_bytes()).unwrap();
            }
        }
        let payload = z.finish().unwrap();
        let mut bytes = vec![0];
        bytes.extend_from_slice(&(rectangles.len() as u16).to_be_bytes());
        bytes.extend_from_slice(&(payload.len() as u32).to_be_bytes());
        bytes.extend(payload);
        bytes
    }

    fn pixel(display: &Display, x: usize, y: usize) -> [u8; 4] {
        for tile in display.tiles.iter() {
            if x >= tile.x
                && y >= tile.y
                && let Some(pixel) = tile
                    .image
                    .get_pixel_checked((x - tile.x) as u32, (y - tile.y) as u32)
            {
                return pixel.0;
            }
        }
        panic!("Missing pixel at ({x}, {y})");
    }

    #[test]
    fn split_blank_frame_and_repeated_rectangles_share_tiles() -> Result<()> {
        let mut decoder = Decoder::default();
        assert!(decoder.receive(&SIZE)?);
        assert!(decoder.display(0).is_none());
        let blank = packet(&[([0, 0, 260, 258], &vec![WHITE; 260 * 258])]);
        assert!(!decoder.receive(&blank[..3])?);
        assert!(!decoder.receive(&blank[3..9])?);
        assert!(decoder.awaiting_frame());
        assert!(decoder.receive(&blank[9..])?);
        let initial = decoder.display(0).unwrap();
        assert!(!decoder.awaiting_frame());
        assert_eq!(initial.tiles.len(), 4);
        assert!(!decoder.receive(&blank)?);
        assert!(Arc::ptr_eq(
            &initial.tiles,
            &decoder.display(0).unwrap().tiles
        ));

        // All four tiles are touched but just one pixel changes.
        let patch = packet(&[([255, 255, 2, 2], &[WHITE, WHITE, WHITE, RED])]);
        assert!(decoder.receive(&patch)?);
        let marked = decoder.display(0).unwrap();
        assert_eq!(pixel(&initial, 256, 256), [255; 4]);
        assert_eq!(pixel(&marked, 256, 256), [0, 0, 255, 255]);
        for i in 0..4 {
            assert_eq!(
                Arc::ptr_eq(&initial.tiles[i].image, &marked.tiles[i].image),
                i != 3
            );
        }
        assert!(!decoder.receive(&patch)?);
        assert!(!decoder.receive(&SIZE)?);
        assert!(Arc::ptr_eq(
            &marked.tiles,
            &decoder.display(0).unwrap().tiles
        ));
        Ok(())
    }

    #[test]
    fn pen_and_partial_rows_follow_all_rotations() -> Result<()> {
        let mut decoder = Decoder::default();
        decoder.receive(&SIZE)?;
        let initial = packet(&[([259, 257, 1, 1], &[RED]), ([256, 256, 1, 1], &[BLUE])]);
        decoder.receive(&initial)?;
        let first = decoder.display(0).unwrap();
        let pen = [100, 1, 3, 1, 1]; // x=259, y=257
        assert!(decoder.receive(&pen)?);
        assert!(!decoder.receive(&pen)?);
        assert!(Arc::ptr_eq(
            &first.tiles,
            &decoder.display(0).unwrap().tiles
        ));

        for (turn, size, point, blue) in [
            (0, (260, 258), (259, 257), (256, 256)),
            (1, (258, 260), (0, 259), (1, 256)),
            (2, (260, 258), (0, 0), (3, 1)),
            (3, (258, 260), (257, 0), (256, 3)),
        ] {
            let rotated = decoder.display(turn).unwrap();
            assert_eq!((rotated.width, rotated.height), size);
            assert_eq!(rotated.pen, Some(point));
            assert_eq!(pixel(&rotated, point.0, point.1), [0, 0, 255, 255]);
            assert!(decoder.receive(&packet(&[([259, 257, 1, 1], &[GREEN])]))?);
            let updated = decoder.display(turn).unwrap();
            assert_eq!(pixel(&updated, point.0, point.1), [0, 255, 0, 255]);
            assert_eq!(pixel(&updated, blue.0, blue.1), [255, 0, 0, 255]);
            assert!(decoder.receive(&initial)?);
        }
        let rotate = [102, 0, 0, 0, 90];
        assert!(decoder.receive(&rotate)?);
        assert!(!decoder.receive(&rotate)?);
        assert_eq!(decoder.display(0).unwrap().pen, Some((257, 0)));
        let upright = decoder.display(1).unwrap();
        assert_eq!(upright.pen, Some((259, 257)));
        assert!(decoder.receive(&[100, 1, 4, 1, 1])?); // outside
        let hidden = decoder.display(1).unwrap();
        assert!(hidden.pen.is_none());
        assert!(Arc::ptr_eq(&upright.tiles, &hidden.tiles));
        Ok(())
    }

    #[test]
    fn larger_first_rectangle_still_requires_valid_checksum() -> Result<()> {
        let mut decoder = Decoder::default();
        decoder.receive(&[104, 0, 0, 0, 2, 0, 1])?;
        decoder.receive(&[100, 0, 1, 0, 0])?;
        let mut large = packet(&[([0, 0, 400, 400], &vec![BLUE; 400 * 400])]);
        assert!(decoder.receive(&large)?);
        let display = decoder.display(0).unwrap();
        assert_eq!((display.width, display.height), (400, 400));
        assert_eq!(display.pen, None);
        assert_eq!(pixel(&display, 399, 399), [255, 0, 0, 255]);
        *large.last_mut().unwrap() ^= 1;
        assert!(decoder.receive(&large).is_err());
        Ok(())
    }
}
