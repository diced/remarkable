package wire

import (
	"strings"
	"testing"
)

func TestProposalDocumentID(t *testing.T) {
	id := strings.Repeat("0123456789abcdef", 4)
	if got := ProposalDocumentID(id); got != "01234567-89ab-4def-8123-456789abcdef" {
		t.Fatalf("tablet proposal UUID changed: %s", got)
	}
	for _, invalid := range []string{"", id[:32], strings.ToUpper(id), id + "0"} {
		if ProposalDocumentID(invalid) != "" {
			t.Fatal("accepted invalid proposal identifier")
		}
	}
}
