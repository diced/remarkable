package wire

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"time"
)

// A screen packet is timestamp (Unix ms), key epoch, Ed25519 signature, ciphertext.
// Sign the domain and header with the ciphertext digest. The device clock and the
// receiver's wall clock bound replay even if the relay withholds a stop notification.
const ScreenHeader = 16 + ed25519.SignatureSize
const MaxScreenPacket = (8 << 20) + 8192

// Signaling records encrypt a viewer challenge, sequence number and SDP or ICE message.
const MaxSignalData = 128 << 10
const MaxSignalPacket = MaxSignalData + 8192
const ScreenLifetime = 20 * time.Second

func ScreenSigningBytes(packet []byte) []byte {
	sum := sha256.Sum256(packet[ScreenHeader:])
	msg := append([]byte("rmcsv/v2/screen-frame\x00"), packet[:16]...)
	return append(msg, sum[:]...)
}

func ScreenTime(packet []byte) int64 { return int64(binary.BigEndian.Uint64(packet[:8])) }

func ValidScreen(vault string, packet []byte, now time.Time) bool {
	if len(packet) <= ScreenHeader+60 || len(packet) > MaxScreenPacket {
		return false
	}
	stamp := time.UnixMilli(ScreenTime(packet))
	pub, err := DecodeID(vault)
	return err == nil && stamp.After(now.Add(-ScreenLifetime)) && !stamp.After(now.Add(5*time.Second)) &&
		ed25519.Verify(pub, ScreenSigningBytes(packet), packet[16:ScreenHeader])
}
