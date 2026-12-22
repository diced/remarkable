package library

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"strings"
	"unicode/utf8"

	"rmcsv/internal/wire"
)

// The desktop v1 Postcard schema uses unsigned varints, little-endian f32s
// and fixed arrays without a length. Decode only that schema, never the local
// search index. A failed bounds check invalidates the complete record.
type inkPostcard struct {
	data []byte
	bad  bool
}

func (p *inkPostcard) take(n int) []byte {
	if p.bad || n < 0 || n > len(p.data) {
		p.bad = true
		return nil
	}
	field := p.data[:n]
	p.data = p.data[n:]
	return field
}

func (p *inkPostcard) number(limit int) int {
	value, n := binary.Uvarint(p.data)
	if p.bad || n <= 0 || value > uint64(limit) || n > 1 && p.data[n-1] == 0 {
		p.bad = true
		return 0
	}
	p.data = p.data[n:]
	return int(value)
}

func (p *inkPostcard) float() float32 {
	b := p.take(4)
	if p.bad {
		return 0
	}
	return math.Float32frombits(binary.LittleEndian.Uint32(b))
}

func (p *inkPostcard) bounds() {
	x, y, w, h := p.float(), p.float(), p.float(), p.float()
	if !(x >= 0 && y >= 0 && w > 0 && h > 0 && x+w <= 1.001 && y+h <= 1.001) {
		p.bad = true
	}
}

func (p *inkPostcard) text() []byte {
	v := p.take(p.number(len(p.data)))
	if !utf8.Valid(v) {
		p.bad = true
	}
	return v
}

func (p *inkPostcard) line(text *strings.Builder, alternatives *[]string) bool {
	p.bounds()
	count := p.number(len(p.data) / 18)
	words := *p
	for range count {
		p.number(maxMCPInk)
		p.number(maxMCPInk)
		p.bounds()
		if p.bad {
			return false
		}
	}
	line := p.text()
	if len(line) == 0 || p.bad {
		return false
	}
	// Word offsets are UTF-8 byte ranges into the following string. Replay
	// the validated descriptors instead of retaining an unbounded word list.
	for range count {
		start, end := words.number(len(line)), words.number(len(line))
		words.take(16)
		if words.bad || start >= end || !utf8.RuneStart(line[start]) ||
			(end < len(line) && !utf8.RuneStart(line[end])) {
			return false
		}
	}
	if text.Len() != 0 {
		text.WriteByte('\n')
	}
	text.Write(line)
	for range p.number(3) {
		if variant := p.text(); len(variant) > 0 {
			*alternatives = append(*alternatives, string(variant))
		}
	}
	y := p.float()
	return !p.bad && y >= 0 && y <= 1
}

// Only the primary text and its alternatives leave the tablet. Bounding
// boxes, page fingerprints and all private cache identifiers stay local.
// No confidence score is included in a v1 recognition record.
func projectMCPInk(raw []byte, pageCount int) ([]byte, error) {
	p := inkPostcard{data: raw}
	count := p.number(65535)
	if count == 0 || len(raw) > maxMCPInk {
		return nil, errMCPInk
	}
	var out bytes.Buffer
	out.WriteByte('[')
	last := 0
	for range count {
		page := wire.MCPOCRPage{Number: p.number(65534) + 1}
		p.take(32)
		if p.bad || page.Number <= last || pageCount > 0 && page.Number > pageCount {
			return nil, errMCPInk
		}
		last = page.Number
		var text strings.Builder
		for range p.number(len(p.data) / 24) {
			if !p.line(&text, &page.Alternatives) {
				return nil, errMCPInk
			}
		}
		if p.bad {
			return nil, errMCPInk
		}
		if text.Len() == 0 {
			continue
		}
		page.Text = text.String()
		row, err := json.Marshal(page)
		if err != nil || out.Len()+len(row)+2 > maxMCPInk {
			clear(row)
			return nil, errMCPInk
		}
		if out.Len() > 1 {
			out.WriteByte(',')
		}
		out.Write(row)
		clear(row)
	}
	if p.bad || len(p.data) != 0 {
		clear(out.Bytes())
		return nil, errMCPInk
	}
	if out.Len() == 1 {
		return nil, nil
	}
	out.WriteByte(']')
	return out.Bytes(), nil
}
