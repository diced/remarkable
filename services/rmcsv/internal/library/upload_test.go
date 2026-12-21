package library

import (
	"errors"
	"strings"
	"testing"

	"rmcsv/internal/wire"
)

func TestUploadDestination(t *testing.T) {
	docs := []Document{
		{Kind: "folder", ID: "1", Title: "Work"},
		{Kind: "folder", ID: "2", Title: "Inbox", Parent: "1"},
		{Kind: "folder", ID: "3", Title: "Inbox", Parent: "1", Trash: true},
		{Kind: "folder", ID: "4", Title: "Old", Trash: true},
		{Kind: "folder", ID: "5", Title: "Inbox", Parent: "4"},
		{Kind: "notebook", ID: "6", Title: "Notes"},
	}
	if parent, err := uploadParent(docs, "Work/Inbox"); err != nil || parent != "2" {
		t.Fatal("failed to resolve the active folder")
	}
	docs = append(docs, Document{Kind: "folder", ID: "7", Title: "Inbox", Parent: "1"})
	for _, folder := range []string{"Work/Inbox", "Old/Inbox", "Notes", "work", "/Work", "Work/", "../Work"} {
		if _, err := uploadParent(docs, folder); !errors.Is(err, ErrInvalidProposal) {
			t.Errorf("accepted ambiguous or unavailable folder %q", folder)
		}
	}
}

func TestInvalidPDFUpload(t *testing.T) {
	for _, title := range []string{"", " ", "A/B", "A\\B", "A\x00B", strings.Repeat("é", 257)} {
		if wire.ValidChangeTitle(title) {
			t.Errorf("accepted invalid title %q", title)
		}
	}
	for _, data := range []string{"", "%%EOF", "%PDF-1.7\ntruncated", strings.Repeat(" ", 1024) + "%PDF-1.7\n%%EOF"} {
		if wire.HasPDFMarkers([]byte(data)) {
			t.Error("accepted an incomplete PDF")
		}
	}
}
