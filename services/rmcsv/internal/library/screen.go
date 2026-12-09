package library

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net/http"
	"time"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

// ShareScreen never captures unless an authenticated reader has requested the live view.
func ShareScreen(ctx context.Context, o *vault.Owner, capture func(context.Context) ([]byte, error)) error {
	if len(o.SigningSeed) != ed25519.SeedSize {
		return errors.New("invalid tablet signing key")
	}
	key := ed25519.NewKeyFromSeed(o.SigningSeed)
	defer clear(key)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _, _ = request(ctx, &o.Access, o.WriteToken, "DELETE", "/screen", nil, 0)
	}()
	var previous [32]byte
	var sent time.Time
	for ctx.Err() == nil {
		_, status, err := request(ctx, &o.Access, o.WriteToken, "HEAD", "/screen", nil, 0)
		if err != nil {
			return err
		}
		if status == http.StatusOK {
			png, err := capture(ctx)
			if err != nil {
				return err
			}
			if len(png) > 8<<20 {
				return errors.New("screen frame exceeds 8 MiB")
			}
			hash := sha256.Sum256(png)
			if hash != previous || time.Since(sent) >= 8*time.Second {
				packet, err := screenPacket(o, key, png)
				clear(png)
				if err != nil {
					return err
				}
				_, _, err = request(ctx, &o.Access, o.WriteToken, "PUT", "/screen", packet, 0)
				if err != nil {
					return err
				}
				sent, previous = time.Now(), hash
			} else {
				clear(png)
			}
		} else {
			sent = time.Time{}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(1500 * time.Millisecond):
		}
	}
	return nil
}

func screenPacket(o *vault.Owner, key ed25519.PrivateKey, png []byte) ([]byte, error) {
	sealed, err := vault.Seal(o.Key, "screen", png)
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
