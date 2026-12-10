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

// ScreenPublisher keeps both tablet capture paths on the same signed, ephemeral stream.
type ScreenPublisher struct{ Owner *vault.Owner }

func (p ScreenPublisher) Wanted(ctx context.Context) (bool, error) {
	o := p.Owner
	_, status, err := request(ctx, &o.Access, o.WriteToken, http.MethodHead, "/screen", nil, 0)
	return status == http.StatusOK, err
}

func (p ScreenPublisher) Publish(ctx context.Context, png []byte) error {
	o := p.Owner
	if len(png) > 8<<20 || len(o.SigningSeed) != ed25519.SeedSize {
		return errors.New("invalid screen frame or tablet signing key")
	}
	key := ed25519.NewKeyFromSeed(o.SigningSeed)
	defer clear(key)
	packet, err := screenPacket(o, key, "screen", png)
	if err != nil {
		return err
	}
	_, _, err = request(ctx, &o.Access, o.WriteToken, http.MethodPut, "/screen", packet, 0)
	return err
}

func (p ScreenPublisher) Clear() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _, _ = request(ctx, &p.Owner.Access, p.Owner.WriteToken, http.MethodDelete, "/screen", nil, 0)
}

// ShareScreen never captures unless an authenticated reader has requested the live view.
func ShareScreen(ctx context.Context, o *vault.Owner, capture func(context.Context) ([]byte, error)) error {
	publisher := ScreenPublisher{o}
	defer publisher.Clear()
	var previous [32]byte
	var sent time.Time
	for ctx.Err() == nil {
		wanted, err := publisher.Wanted(ctx)
		if err != nil {
			return err
		}
		if wanted {
			png, err := capture(ctx)
			if err != nil {
				return err
			}
			if len(png) > 8<<20 {
				return errors.New("screen frame exceeds 8 MiB")
			}
			hash := sha256.Sum256(png)
			if hash != previous || time.Since(sent) >= 8*time.Second {
				err = publisher.Publish(ctx, png)
				clear(png)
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

func screenPacket(o *vault.Owner, key ed25519.PrivateKey, kind string, content []byte) ([]byte, error) {
	sealed, err := vault.Seal(o.Key, kind, content)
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
