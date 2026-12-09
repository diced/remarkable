package wire

// Proposal ciphertext wraps a bounded JSON header followed by optional native file bytes.
const (
	MaxProposalFile   = 64 << 20
	MaxProposalHeader = 8 << 10
	MinProposalSize   = 32 + 12 + 16 + 4
	MaxProposalSize   = MinProposalSize + MaxProposalHeader + MaxProposalFile
)
