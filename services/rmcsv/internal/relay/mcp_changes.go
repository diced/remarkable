package relay

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"

	"rmcsv/internal/wire"
)

// Bind a receipt to this connection across token rotation and snapshot refresh.
// The tag authenticates whether the proposal creates an item, so the tablet's
// expected UUID is meaningful even after the queue entry disappears.
func (g mcpGrant) changeID(vault, proposal string, create bool) string {
	raw, err := wire.DecodeID(proposal)
	if err != nil || !g.shared() || len(g.capability) != 32 {
		return ""
	}
	kind := "e"
	if create {
		kind = "c"
	}
	mac := hmac.New(sha256.New, g.capability)
	mac.Write([]byte("rmcsv/v2/chatgpt/change/" + vault + "/" + g.Connection + "/" + kind + "/" + proposal))
	return kind + base64.RawURLEncoding.EncodeToString(append(raw, mac.Sum(nil)[:16]...))
}

func (s *sharedView) proposalForChange(id string) (proposal, expectedID string, err error) {
	if id == "" {
		return "", "", nil
	}
	invalid := errors.New("use the change_id returned by a write on this ChatGPT connection")
	if len(id) != 65 || (id[0] != 'c' && id[0] != 'e') {
		return "", "", invalid
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(id[1:])
	if err != nil || len(raw) != 48 {
		return "", "", invalid
	}
	proposal = hex.EncodeToString(raw[:32])
	create := id[0] == 'c'
	expected := s.grant.changeID(s.vault, proposal, create)
	if !hmac.Equal([]byte(expected), []byte(id)) {
		return "", "", invalid
	}
	if create {
		expectedID = wire.ProposalDocumentID(proposal)
	}
	return proposal, expectedID, nil
}

func (r *syncResult) countChanges(rows []proposalEntry, target string) {
	for _, row := range rows {
		if row.Conflict {
			r.Conflicts++
		} else {
			r.Pending++
		}
		if row.ID == target {
			r.ChangeStatus = "pending"
			if row.Conflict {
				r.ChangeStatus = "conflict"
			}
		}
	}
	if target != "" && r.ChangeStatus == "" {
		r.ChangeStatus = "not_in_queue"
		r.ChangeNote = "A change can leave the queue after sync or dismissal. Check the shared item before retrying."
	}
}
