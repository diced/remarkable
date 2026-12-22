//go:build linux || darwin

package relay

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math/rand/v2"
	"os"
	"testing"

	"rmcsv/internal/wire"
)

// Isolate the relay/worker transfer using the selected-image export path.
// This transports the same synthetic JPEGs in both versions, without OCR,
// network, handwriting rendering, the grant store or the download cache.
func TestMCPMeasurementsTransport(t *testing.T) {
	if os.Getenv("RMCSV_BENCH") == "" {
		t.Skip("opt-in synthetic worker measurements")
	}
	img := image.NewGray(image.Rect(0, 0, 768, 1024))
	rng := rand.New(rand.NewPCG(42, 9))
	for i := range img.Pix {
		img.Pix[i] = byte(rng.Uint32())
	}
	var payload bytes.Buffer
	if err := jpeg.Encode(&payload, img, &jpeg.Options{Quality: 84}); err != nil {
		t.Fatal(err)
	}
	const pages = 24
	input := renderInput{ID: "test", Action: "pdf"}
	for i := range pages {
		input.Files = append(input.Files, renderFile{fmt.Sprintf("test/%d.jpg", i+1), int64(payload.Len())})
	}
	m := new(mcpService)
	measureMCP(t, "pdf_transfer", 3, func() (int, bool) {
		res, err := m.invokeRenderer(t.Context(), input, func(_ context.Context, w io.Writer) error {
			for range pages {
				if _, err := w.Write(payload.Bytes()); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return len(res.PDF), wire.HasPDFMarkers(res.PDF) && res.Count == pages
	})
}
