package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
)

const (
	frameBufferSize = 8192
	dataPrefix      = `,"data":"`
	dataSuffix      = "\"}\n"
)

// Like bufio.ReadBytes, retain complete fragments only until the newline.
// Keeping them separate avoids joining an entire screenshot to parse its header.
func readFrame(in *bufio.Reader, p *packet) error {
	parts := make([][]byte, 0, 32)
	total := 0
	for {
		b, err := in.ReadSlice('\n')
		total += len(b)
		if total > maxFrame {
			return io.ErrShortBuffer
		}
		if err == bufio.ErrBufferFull {
			parts = append(parts, bytes.Clone(b))
			continue
		}
		if err != nil {
			return err
		}
		if len(parts) == 0 {
			return json.Unmarshal(b, p)
		}
		parts = append(parts, b)
		break
	}

	// Qt and writeItem send plain Base64 as the last field. Leave any other
	// shape (including escapes or more fields) to the usual JSON decoder.
	last := len(parts) - 1
	first, end := parts[0], parts[last]
	start := bytes.Index(first, []byte(dataPrefix))
	if start < 0 || !bytes.HasSuffix(end, []byte(dataSuffix)) {
		return json.Unmarshal(bytes.Join(parts, nil), p)
	}
	start += len(dataPrefix)
	parts[0], parts[last] = first[start:], end[:len(end)-len(dataSuffix)]
	for _, b := range parts {
		if bytes.IndexByte(b, '"') >= 0 || bytes.IndexByte(b, '\\') >= 0 || bytes.IndexByte(b, '\r') >= 0 {
			parts[0], parts[last] = first, end
			return json.Unmarshal(bytes.Join(parts, nil), p)
		}
	}
	// Parse the complete envelope with an empty data field. ReadSlice excludes
	// embedded newlines. The check above leaves raw CR to JSON, since the
	// Base64 decoder alone would silently skip it.
	header := append(bytes.Clone(first[:start]), dataSuffix...)
	if err := json.Unmarshal(header, p); err != nil {
		return err
	}
	var err error
	p.Data, err = decodePayload(parts, total-start-len(dataSuffix))
	return err
}

// Base64 groups can span fragments. Decode complete groups into the final
// buffer and carry at most three encoded bytes across a boundary.
func decodePayload(parts [][]byte, size int) ([]byte, error) {
	if size%4 != 0 {
		return nil, base64.CorruptInputError(size)
	}
	data := make([]byte, base64.StdEncoding.DecodedLen(size))
	var scratch [frameBufferSize + 3]byte
	carry, offset := 0, 0
	for _, part := range parts {
		b := append(scratch[:carry], part...)
		complete := len(b) / 4 * 4
		n, err := base64.StdEncoding.Decode(data[offset:], b[:complete])
		if err != nil {
			return nil, err
		}
		// Only the last group in the entire payload can contain padding.
		if size != complete && n != base64.StdEncoding.DecodedLen(complete) {
			return nil, base64.CorruptInputError(offset/3*4 + complete - 1)
		}
		size -= complete
		offset += n
		carry = copy(scratch[:], b[complete:])
	}
	return data[:offset], nil
}
