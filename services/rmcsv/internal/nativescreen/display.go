package nativescreen

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"sync"
)

const maxPixels = 8 << 20
const maxFrame = 2*maxPixels + (256 << 10)

var errFrame = errors.New("invalid native screen update")
var be = binary.BigEndian
var errDimensions = errors.New("display dimensions")
var errBeforeSize = errors.New("update before display dimensions")
var errRect = errors.New("rectangle layout")
var errFragment = errors.New("fragment length")

func screenError(err error) string {
	for _, known := range []error{errDimensions, errBeforeSize, errRect, errFragment, zlib.ErrHeader, zlib.ErrChecksum, io.ErrUnexpectedEOF} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "invalid frame"
}

type display struct {
	mu                      sync.Mutex
	frame                   []byte
	expected                int
	pixels                  *image.RGBA
	version, encodedVersion uint64
	encoded                 []byte
	ready                   bool
	cursor                  image.Point
	rotation                int
}

func validSize(w, h int) bool { return w > 0 && h > 0 && w <= 8192 && h <= 8192 && w*h <= maxPixels }
func (d *display) resize(w, h int) {
	bounds := image.Rect(0, 0, w, h)
	if d.pixels != nil && d.pixels.Rect == bounds {
		return
	}
	d.pixels = image.NewRGBA(bounds)
	draw.Draw(d.pixels, bounds, image.White, image.Point{}, draw.Src)
	d.ready = false
}
func (d *display) receive(chunk []byte) error {
	if len(chunk) == 0 {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.frame) > 0 || chunk[0] == 0 {
		return d.receiveFrame(chunk)
	}
	switch chunk[0] {
	case 104:
		if len(chunk) < 7 {
			return errFrame
		}
		w, h := int(be.Uint16(chunk[3:])), int(be.Uint16(chunk[5:]))
		if !validSize(w, h) {
			return errDimensions
		}
		d.resize(w, h)
	case 100:
		if len(chunk) < 5 {
			return errFrame
		}
		p := image.Pt(int(be.Uint16(chunk[1:])), int(be.Uint16(chunk[3:])))
		if p != d.cursor {
			d.cursor = p
			d.version++
		}
	case 101:
		return io.EOF
	case 102:
		if len(chunk) < 5 {
			return errFrame
		}
		degrees := int((360 - be.Uint32(chunk[1:])%360) % 360)
		if degrees%90 == 0 && degrees != d.rotation {
			d.rotation = degrees
			d.version++
		}
	}
	return nil
}
func (d *display) receiveFrame(chunk []byte) error {
	if len(d.frame) < 7 {
		n := min(7-len(d.frame), len(chunk))
		d.frame = append(d.frame, chunk[:n]...)
		chunk = chunk[n:]
		if len(d.frame) < 7 {
			return nil
		}
		size := be.Uint32(d.frame[3:])
		if size == 0 || size > maxFrame {
			return errFrame
		}
		d.expected = 7 + int(size)
		frame := make([]byte, 7, d.expected)
		copy(frame, d.frame)
		d.frame = frame
	}
	if len(chunk) > d.expected-len(d.frame) {
		return errFragment
	}
	d.frame = append(d.frame, chunk...)
	if len(d.frame) != d.expected {
		return nil
	}
	frame := d.frame
	d.frame = nil
	if err := d.update(frame); err != nil {
		d.ready = false
		return err
	}
	return nil
}
func (d *display) update(frame []byte) error {
	count := int(be.Uint16(frame[1:]))
	if d.pixels == nil {
		return errBeforeSize
	}
	if count > 8192 {
		return errFrame
	}
	compressed := bytes.NewReader(frame[7:])
	zr, err := zlib.NewReader(compressed)
	if err != nil {
		return err
	}
	defer zr.Close()
	var rect [12]byte
	var row [8192 * 2]byte
	total := 0
	for i := 0; i < count; i++ {
		if _, err = io.ReadFull(zr, rect[:]); err != nil {
			return err
		}
		x, y := int(be.Uint16(rect[:])), int(be.Uint16(rect[2:]))
		w, h := int(be.Uint16(rect[4:])), int(be.Uint16(rect[6:]))
		if !validSize(w, h) || be.Uint32(rect[8:]) != uint32(w*h*2) {
			return errRect
		}
		total += 12 + w*h*2
		if total > maxFrame {
			return errFrame
		}
		if i == 0 && x == 0 && y == 0 && (w > d.pixels.Rect.Dx() || h > d.pixels.Rect.Dy()) {
			d.resize(w, h)
		}
		if !image.Rect(x, y, x+w, y+h).In(d.pixels.Rect) {
			return errFrame
		}
		for line := 0; line < h; line++ {
			if _, err = io.ReadFull(zr, row[:2*w]); err != nil {
				return err
			}
			off := d.pixels.PixOffset(x, y+line)
			dst := d.pixels.Pix[off : off+4*w]
			for col := 0; col < w; col++ {
				pixel := binary.LittleEndian.Uint16(row[2*col:])
				r, g, b := byte(pixel>>11), byte(pixel>>5)&63, byte(pixel)&31
				copy(dst[col*4:], []byte{r<<3 | r>>2, g<<2 | g>>4, b<<3 | b>>2, 255})
			}
		}
	}
	// xochitl also emits Z_SYNC_FLUSH without a final zlib block. All declared
	// rectangle bytes must still be present and the stream must have no extra data.
	var extra [1]byte
	n, err := io.ReadFull(zr, extra[:])
	nativeFlush := err == io.ErrUnexpectedEOF && count > 0
	if n != 0 || compressed.Len() != 0 || (err != io.EOF && !nativeFlush) {
		return errFrame
	}
	if count > 0 {
		d.version++
		d.ready = true
	}
	return nil
}

func (d *display) snapshot(after uint64, heartbeat bool) ([]byte, uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.ready || d.version == after && !heartbeat {
		return nil, 0
	}
	if d.encodedVersion != d.version {
		var out bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		canvas, pen := d.presentation()
		restore := overlayPen(canvas, pen)
		err := enc.Encode(&out, canvas)
		restore()
		if err != nil || out.Len() > 8<<20 {
			return nil, 0
		}
		d.encoded, d.encodedVersion = out.Bytes(), d.version
	}
	return d.encoded, d.version
}

func (d *display) presentation() (*image.RGBA, image.Point) {
	src, p := d.pixels, d.cursor
	if p == (image.Point{}) || !p.In(src.Rect) {
		p = image.Pt(-1, -1)
	}
	if d.rotation == 0 {
		return src, p
	}
	w, h := src.Rect.Dx(), src.Rect.Dy()
	bounds := src.Rect
	if d.rotation != 180 {
		bounds = image.Rect(0, 0, h, w)
	}
	dst := image.NewRGBA(bounds)
	rotate := func(x, y int) image.Point {
		switch d.rotation {
		case 90:
			return image.Pt(h-1-y, x)
		case 180:
			return image.Pt(w-1-x, h-1-y)
		default:
			return image.Pt(y, w-1-x)
		}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			q := rotate(x, y)
			dst.SetRGBA(q.X, q.Y, src.RGBAAt(x, y))
		}
	}
	return dst, rotate(p.X, p.Y)
}

// Save only the cursor footprint. Copying an entire tablet screen on every
// pointer movement would briefly double the working set on a reMarkable 2.
func overlayPen(img *image.RGBA, p image.Point) func() {
	if !p.In(img.Rect) {
		return func() {}
	}
	area := image.Rect(p.X-4, p.Y-4, p.X+5, p.Y+5).Intersect(img.Rect)
	saved := image.NewRGBA(area)
	draw.Draw(saved, area, img, area.Min, draw.Src)
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			dx, dy := x-p.X, y-p.Y
			switch r := dx*dx + dy*dy; {
			case r < 9:
				img.SetRGBA(x, y, color.RGBA{A: 255})
			case r <= 16:
				img.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
			}
		}
	}
	return func() { draw.Draw(img, area, saved, area.Min, draw.Src) }
}
