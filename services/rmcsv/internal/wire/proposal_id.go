package wire

import "fmt"

// ProposalDocumentID is the tablet's stable UUID for a newly queued item.
// A retry of the same proposal addresses the same document.
func ProposalDocumentID(id string) string {
	if !ValidID(id) {
		return ""
	}
	return fmt.Sprintf("%s-%s-4%s-8%s-%s", id[:8], id[8:12], id[13:16], id[17:20], id[20:32])
}
