package relay

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReadSyncedEPUB(t *testing.T) {
	body := "Summarize & group <these>\n\n" + strings.Repeat("ä", 4800)
	book, err := noteEPUB("Trip notes", body)
	if err != nil {
		t.Fatal(err)
	}
	sections, err := epubText(book)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(sections, "")
	if len(sections) != 2 || !strings.Contains(joined, "Summarize & group <these>") || !strings.Contains(joined, strings.Repeat("ä", 4800)) || strings.Contains(joined, "font-size") {
		t.Fatal("expected spine text without markup or styles")
	}
	for _, s := range sections {
		if !utf8.ValidString(s) || len(s) > 8192 {
			t.Fatal("invalid text section")
		}
	}
	if _, err := epubText([]byte("not a book")); err == nil {
		t.Fatal("accepted malformed book")
	}
}
