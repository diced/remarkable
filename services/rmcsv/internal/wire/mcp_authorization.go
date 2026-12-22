package wire

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

type MCPAuthorization struct {
	Connection string `json:"connection"`
	Expires    int64  `json:"expires"`
	MAC        string `json:"mac"`
}

// MCPActionMAC binds an existing-item edit to one proposal on one signed
// snapshot. All fields must be validated as NUL-free before accepting a tag.
func MCPActionMAC(key []byte, vaultID, proposalID, base, action, document, parent, name string, favorite *bool) string {
	pinned := ""
	if favorite != nil {
		pinned = strconv.FormatBool(*favorite)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(strings.Join([]string{vaultID, proposalID, base, action, document, parent, name, pinned}, "\x00")))
	return hex.EncodeToString(mac.Sum(nil))
}
