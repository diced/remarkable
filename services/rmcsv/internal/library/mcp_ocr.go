package library

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

const maxMCPInk = 32 << 20

var errMCPInk = errors.New("invalid shared handwriting record")

type mcpInkInventory struct {
	Revision uint64            `json:"revision"`
	Cursor   string            `json:"cursor"`
	Records  map[string]string `json:"records"`
}

// Match rmcsv-core's ink_sync.rs. No secret capable of opening the
// original records is included in the ChatGPT share.
func mcpInkAddress(key []byte, id string) []byte {
	address, _ := hkdf.Key(sha256.New, key, []byte("rmcsv/v2/handwriting/address/v1"), id, 32)
	return address
}

// Rust hashes the complete signed document package in verified path order,
// before the MCP file allowlist and tombstone filter. Moving, favoriting or
// renaming a document changes only its metadata, which is excluded.
func (m *manifest) mcpInkVersion(key []byte, d *wire.MCPDocument) string {
	if (d.Kind != "notebook" && d.Kind != "pdf") ||
		!slices.ContainsFunc(d.Files, func(f wire.MCPFile) bool { return strings.HasSuffix(f.Path, ".rm") }) {
		return ""
	}
	source := sha256.New()
	var count int
	var size int64
	for e := range m.packageMembers(d.ID) {
		if e.Dir {
			continue
		}
		count++
		size += e.Size
		if count > 65535 || size > 256<<20 {
			return ""
		}
		if e.Path != d.ID+".metadata" {
			source.Write(binary.BigEndian.AppendUint32(nil, uint32(len(e.Path))))
			source.Write([]byte(e.Path))
			source.Write([]byte(e.Hash))
		}
	}
	input := source.Sum(mcpInkAddress(key, d.ID))
	version := func(domain string) string {
		tag, _ := hkdf.Key(sha256.New, key, []byte(domain), string(input), 32)
		return hex.EncodeToString(tag)
	}
	if !d.CorrectedInkOrder {
		normal := version("rmcsv/v2/handwriting/version/v1")
		if d.OCRVersion == "" || d.OCRVersion == normal {
			return normal
		}
		// An OCR-only wake reuses the authenticated snapshot of this
		// exact head without fetching every .content descriptor again.
	}
	corrected := version("rmcsv/v2/handwriting/version/v2")
	if !d.CorrectedInkOrder && d.OCRVersion != corrected {
		return ""
	}
	d.CorrectedInkOrder = true
	return corrected
}

// Each packet is version || salt || nonce || padded, authenticated Postcard.
// It uses distinct AAD and a larger limit than ordinary vault objects. Open
// in place and let the caller clear the entire buffer after conversion.
func openMCPInk(o *vault.Owner, handle, version string, packet []byte) ([]byte, error) {
	tag, err := wire.DecodeID(version)
	if err != nil || len(packet) < 32+vault.CiphertextSize(0) || len(packet) > maxMCPInk ||
		!bytes.Equal(tag, packet[:32]) {
		return nil, errMCPInk
	}
	key, err := hkdf.Key(sha256.New, o.Key, packet[32:64], "rmcsv/v2/handwriting/record/v1", 32)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	binding := o.Vault + ":" + strconv.FormatUint(o.Epoch, 10) + ":" + handle + ":" + version
	body, err := box.Open(packet[64:64], nil, packet[64:], []byte(binding))
	if err != nil {
		return nil, errMCPInk
	}
	n := int(binary.BigEndian.Uint32(body))
	if n < 0 || n > len(body)-4 || 32+vault.CiphertextSize(n) != len(packet) {
		return nil, errMCPInk
	}
	return body[4 : 4+n], nil
}

func getMCPInk(ctx context.Context, o *vault.Owner) (map[string]string, error) {
	raw, status, err := request(ctx, &o.Access, o.ReadToken, http.MethodGet, "/handwriting", nil, 3<<20)
	if status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var index mcpInkInventory
	if status != http.StatusOK || json.Unmarshal(raw, &index) != nil || !wire.ValidID(index.Cursor) ||
		index.Records == nil || len(index.Records) > 16384 || index.Revision != o.Checkpoint.Sequence {
		return nil, errMCPInk
	}
	return index.Records, nil
}

// OCR is optional and rebuildable. Only the current version authenticated
// for a visible signed document may be reused or converted. A cleared index
// or an invalid, stale or missing packet removes the derivative on refresh.
func copyMCPOCR(ctx context.Context, o *vault.Owner, r *wire.MCPRefresh, key []byte, s *wire.MCPSnapshot, previous []wire.MCPDocument) error {
	if !r.All || !s.All || !s.Ready || o.Checkpoint == nil || (r.InkReset != "" && !wire.ValidID(r.InkReset)) {
		return errSharePermission
	}
	// An older relay strictly decodes the old snapshot schema. Only send
	// OCR derivatives to a relay that advertised an index generation.
	if r.InkGeneration == "" {
		s.InkReset = ""
		for i := range s.Documents {
			s.Documents[i].OCRVersion = ""
		}
		return nil
	}
	if !wire.ValidID(r.InkGeneration) {
		return errSharePermission
	}
	// A clear followed by re-recognition can reproduce an identical source
	// version with different text. Never reuse a derivative across a clear.
	if s.InkReset != r.InkReset {
		previous = nil
	}
	s.InkReset = r.InkReset
	if !slices.ContainsFunc(s.Documents, func(d wire.MCPDocument) bool { return d.OCRVersion != "" }) {
		return nil
	}
	records, err := getMCPInk(ctx, o)
	if err != nil {
		return err
	}
	prior := make(map[string]wire.MCPDocument)
	for _, d := range previous {
		if d.OCRVersion != "" {
			prior[d.ID] = d
		}
	}
documents:
	for i := range s.Documents {
		d := &s.Documents[i]
		if d.OCRVersion == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.Expires != 0 && r.Expires <= time.Now().Unix() {
			return errSharePermission
		}
		version := d.OCRVersion
		// Keep the expected tag for corrected order even before the new
		// desktop uploads OCR. Only a matching .ocr file supplies text.
		if !d.CorrectedInkOrder {
			d.OCRVersion = ""
		}
		handle := hex.EncodeToString(mcpInkAddress(o.Key, d.ID))
		if records[handle] != version {
			continue
		}
		name := d.ID + ".ocr"
		if old := prior[d.ID]; old.OCRVersion == version {
			for _, f := range old.Files {
				if f.Path == name && f.Size > 0 && f.Size <= maxMCPInk {
					f.Chunks = slices.Clone(f.Chunks)
					d.Files = append(d.Files, f)
					d.OCRVersion = version
					continue documents
				}
			}
		}
		f, err := copyInkRecord(ctx, o, r, key, d, handle, version)
		if err != nil {
			return err
		}
		if f != nil {
			d.Files = append(d.Files, *f)
			d.OCRVersion = version
		}
	}
	return nil
}

func copyInkRecord(ctx context.Context, o *vault.Owner, r *wire.MCPRefresh, key []byte, d *wire.MCPDocument, handle, version string) (*wire.MCPFile, error) {
	packet, status, err := request(ctx, &o.Access, o.ReadToken, http.MethodGet, "/handwriting/"+handle, nil, maxMCPInk)
	if status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer clear(packet)
	raw, err := openMCPInk(o, handle, version, packet)
	if err != nil {
		return nil, nil
	}
	data, err := projectMCPInk(raw, d.PageCount)
	if err != nil || len(data) == 0 {
		return nil, nil
	}
	defer clear(data)
	f := wire.MCPFile{Path: d.ID + ".ocr", Size: int64(len(data)), Hash: digest(data)}
	box, aad, err := wire.MCPFileBox(o.Vault, r.Connection, key, f.Hash)
	if err != nil {
		return nil, err
	}
	for part := range slices.Chunk(data, chunkSize) {
		if r.Expires != 0 && r.Expires <= time.Now().Unix() {
			return nil, errSharePermission
		}
		address, err := putMCPChunk(ctx, o, r, box.Seal(nil, nil, part, aad))
		if err != nil {
			return nil, err
		}
		f.Chunks = append(f.Chunks, address)
	}
	return &f, nil
}
