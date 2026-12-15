//! Bound the actual serialized bytes, including the ZIP directory and PDF
//! cross-reference table. ZIP seeks back to rewrite local file headers.
use std::io::{self, Seek, SeekFrom, Write};

pub(super) struct Limited<W> {
    writer: W,
    position: u64,
    limit: u64,
}

impl<W> Limited<W> {
    pub fn new(writer: W, limit: usize) -> Self {
        Self {
            writer,
            position: 0,
            limit: limit as u64,
        }
    }

    fn check(&self, end: u64) -> io::Result<()> {
        if end > self.limit {
            return Err(io::Error::other(format!(
                "The export exceeds {} MiB. Try fewer pages.",
                self.limit >> 20
            )));
        }
        Ok(())
    }
}

impl<W: Write> Write for Limited<W> {
    fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
        self.check(self.position.saturating_add(bytes.len() as u64))?;
        let n = self.writer.write(bytes)?;
        self.position += n as u64;
        Ok(n)
    }
    fn flush(&mut self) -> io::Result<()> {
        self.writer.flush()
    }
}

impl<W: Seek> Seek for Limited<W> {
    fn seek(&mut self, from: SeekFrom) -> io::Result<u64> {
        self.position = self.writer.seek(from)?;
        self.check(self.position)?;
        Ok(self.position)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Cursor;

    #[test]
    fn limit_counts_real_extent_including_seek_and_header_rewrites() {
        let mut cursor = Cursor::new(Vec::new());
        let mut writer = Limited::new(&mut cursor, 16);
        writer.write_all(&[0; 16]).unwrap();
        assert!(writer.write_all(&[1]).is_err());
        writer.rewind().unwrap();
        writer.write_all(&[2; 4]).unwrap();
        assert!(writer.seek(SeekFrom::Start(18)).is_err());
        assert!(writer.write_all(&[0, 1]).is_err());
        writer.seek(SeekFrom::End(-1)).unwrap();
        writer.write_all(&[3]).unwrap();
        assert_eq!(cursor.get_ref().len(), 16);
        assert_eq!(&cursor.get_ref()[..4], &[2; 4]);
        assert_eq!(cursor.get_ref()[15], 3);
    }
}
