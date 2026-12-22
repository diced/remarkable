package library

import (
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
	"strings"
	"testing"
)

func TestReaderAutoProof(t *testing.T) {
	o := &vault.Owner{Access: vault.Access{Key: make([]byte, 32), Vault: strings.Repeat("ab", 32)}}
	for i := range o.Key {
		o.Key[i] = byte(i)
	}
	r := wire.MCPRefresh{Connection: strings.Repeat("cd", 32), Mode: "catalog", Snapshot: make([]byte, 64)}
	for i := range r.Snapshot {
		r.Snapshot[i] = 255 - byte(i)
	}
	const want = "35d7d3c5e64109b3289991f8329fa04a6c7e7c02d41219b4429e3d38fc92210e"
	if got, err := mcpAutoProof(o, &r); err != nil || got != want {
		t.Fatal("reader and writer disagree about consent")
	}
	r.Mode = "organize"
	if got, err := mcpAutoProof(o, &r); err != nil || got == want {
		t.Fatal("permission change didn't invalidate consent")
	}
	r.Expires = 1
	if _, err := mcpAutoProof(o, &r); err == nil {
		t.Fatal("expired permission")
	}
}
