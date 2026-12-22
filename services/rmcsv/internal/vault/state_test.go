package vault

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStateReadMatchesCheckedSize(t *testing.T) {
	const data = `{"version":1}`
	var value struct{ Version int }
	if err := decodeState(strings.NewReader(data), int64(len(data)+1), &value); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short state read: %v", err)
	}
	if err := decodeState(strings.NewReader(data+" "), int64(len(data)), &value); err == nil {
		t.Fatal("accepted state that grew after open")
	}
	if value.Version != 0 {
		t.Fatal("decoded state before checking length")
	}

	path := filepath.Join(t.TempDir(), "state")
	save := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	atLimit := data + strings.Repeat(" ", maxStateSize-len(data))
	save(atLimit)
	if err := Load(path, &value); err != nil || value.Version != 1 {
		t.Fatalf("valid state at the limit: %v", err)
	}
	save(atLimit + " ")
	if Load(path, &value) == nil {
		t.Fatal("accepted oversized state")
	}
}
