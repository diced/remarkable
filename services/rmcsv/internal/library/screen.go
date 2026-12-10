package library

import (
	"crypto/ed25519"
	"encoding/binary"
	"time"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

// ScreenPublisher signs and encrypts ephemeral records for each screen viewer.
type ScreenPublisher struct{ Owner *vault.Owner }

func screenPacket(o *vault.Owner, key ed25519.PrivateKey, content []byte) ([]byte, error) {
	sealed, err := vault.Seal(o.Key, "screen-signal", content)
	if err != nil {
		return nil, err
	}
	packet := make([]byte, wire.ScreenHeader+len(sealed))
	binary.BigEndian.PutUint64(packet[:8], uint64(time.Now().UnixMilli()))
	binary.BigEndian.PutUint64(packet[8:16], o.Epoch)
	copy(packet[wire.ScreenHeader:], sealed)
	copy(packet[16:wire.ScreenHeader], ed25519.Sign(key, wire.ScreenSigningBytes(packet)))
	return packet, nil
}
