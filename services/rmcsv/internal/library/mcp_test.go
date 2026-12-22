package library

import (
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

func TestMCPAuthorization(t *testing.T) {
	o, err := vault.NewOwner("https://example.org")
	if err != nil {
		t.Fatal(err)
	}
	id, connection := strings.Repeat("a", 64), strings.Repeat("b", 64)
	base := base64.StdEncoding.EncodeToString(make([]byte, 64))
	const doc = "10000000-0000-4000-8000-000000000001"
	encode := func(mode string, expiry int64) string {
		t.Helper()
		key, err := hkdf.Key(sha256.New, o.Key, []byte(o.Vault), "rmcsv/v2/chatgpt/"+mode+"/"+connection+"/"+strconv.FormatInt(expiry, 10), 32)
		if err != nil {
			t.Fatal(err)
		}
		pinned := false
		auth := wire.MCPAuthorization{Connection: connection, Expires: expiry, MAC: wire.MCPActionMAC(key, o.Vault, id, base, "favorite", doc, "", "", &pinned)}
		b, err := json.Marshal(map[string]any{"version": 1, "action": "favorite", "base": base, "document": doc, "favorite": pinned, "authorization": auth})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	valid := func(header string) bool {
		buf := binary.BigEndian.AppendUint32(nil, uint32(len(header)))
		return validMCPChange(o, id, append(buf, header...))
	}
	allowed := encode("organize", 0)
	if !valid(allowed) || !valid(encode("organize", time.Now().Unix()+3600)) {
		t.Fatal("expected authorized unfavorite to be allowed")
	}
	for name, bad := range map[string]string{
		"expired":              encode("organize", time.Now().Unix()-1),
		"different permission": encode("catalog", 0),
		"different connection": strings.Replace(allowed, connection, id, 1),
		"different expiry":     strings.Replace(allowed, `"expires":0`, `"expires":4000000000`, 1),
		"different document":   strings.Replace(allowed, doc, "20000000-0000-4000-8000-000000000002", 1),
		"different favorite":   strings.Replace(allowed, "false", "true", 1),
		"case alias":           strings.Replace(allowed, `"document"`, `"Document"`, 1),
		"null boolean":         strings.Replace(allowed, "false", "null", 1),
		"extra key":            `{"parent":"",` + allowed[1:],
		"duplicate key":        `{"favorite":true,` + allowed[1:],
		"duplicate expiry":     strings.Replace(allowed, `"expires":0`, `"expires":0,"expires":0`, 1),
		"extra permission":     strings.Replace(allowed, `"expires":0`, `"expires":0,"trash":true`, 1),
	} {
		if valid(bad) {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestMCPCreateConstraints(t *testing.T) {
	prefix := `{"version":1,"base":"` + base64.StdEncoding.EncodeToString(make([]byte, 64)) + `","name":"Book",`
	for _, tail := range []string{
		`"action":"upload","parent":"","format":"rmdoc"}`,
		`"action":"upload","parent":"","format":"epub"}`,
		`"action":"folder","parent":"10000000-0000-4000-8000-000000000001"}`,
		`"action":"folder","parent":"","folder":"../Inbox"}`,
		`"action":"folder","parent":"","document":""}`,
		`"action":"folder","parent":"","dependsOn":[]}`,
	} {
		header := prefix + tail
		buf := binary.BigEndian.AppendUint32(nil, uint32(len(header)))
		buf = append(buf, header...)
		if strings.Contains(tail, "upload") {
			buf = append(buf, "%PDF-1.4\n%%EOF"...)
		}
		if validMCPChange(nil, "", buf) {
			t.Errorf("accepted invalid creation %s", tail)
		}
	}
}
