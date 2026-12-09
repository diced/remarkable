package wire

// The relay checks the login credential and stores this opaque AEAD envelope.
// Version 1 fixes the KDF parameters in the clients, never in a server response.
type PassphraseBox struct {
	Version int    `json:"version"`
	Sealed  []byte `json:"sealed"`
}

type PassphraseRecord struct {
	PassphraseBox
	TokenHash string `json:"token_hash"`
}
