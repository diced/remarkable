package library

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"rmcsv/internal/vault"
)

// ReaderSite validates a URL supplied by the owner, independently of the relay.
func ReaderSite(value, relay string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))) {
		return nil, errors.New("reader site must be a trusted HTTPS address (numeric loopback HTTP is supported locally)")
	}
	store, err := url.Parse(relay)
	if err != nil {
		return nil, errors.New("invalid relay URL")
	}
	port := func(v *url.URL) string {
		if v.Port() != "" {
			return v.Port()
		}
		if v.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	if strings.EqualFold(u.Hostname(), store.Hostname()) && u.Scheme == store.Scheme && port(u) == port(store) {
		return nil, errors.New("serve the reader from an origin independently controlled from the storage relay")
	}
	return u, nil
}

// LinkBrowser uses a one-time invitation as a secret shared directly by the owner
// and browser. The storage service receives derived mailbox credentials, never
// the secret required to authenticate the browser's chosen public key.
func LinkBrowser(parent context.Context, o *vault.Owner, site string, present func(string) error, approve func(context.Context, string) (bool, error)) error {
	if err := o.Validate(); err != nil {
		return err
	}
	if o.Checkpoint == nil || o.Checkpoint.Sequence <= o.RotatedAt {
		return errors.New("publish the current vault before linking a browser")
	}
	u, err := ReaderSite(site, o.URL)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	secret := make([]byte, 32)
	rand.Read(secret)
	defer clear(secret)
	derive := func(label string) string {
		h := sha256.New()
		h.Write([]byte("rmcsv/link/" + label + "\x00"))
		h.Write(secret)
		return hex.EncodeToString(h.Sum(nil))
	}
	room := "/links/" + derive("room")
	bearer := derive("auth")
	body, err := json.Marshal(map[string]string{"token_hash": digest([]byte(bearer))})
	if err != nil {
		return err
	}
	if _, _, err = request(ctx, &o.Access, o.WriteToken, "PUT", room, body, 1024); err != nil {
		return fmt.Errorf("open browser pairing: %w", err)
	}
	granted := false
	defer func() {
		if !granted {
			cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			_, _, _ = request(cleanup, &o.Access, o.WriteToken, "DELETE", room, nil, 1024)
		}
	}()
	fragment := url.Values{"relay": {o.URL}, "vault": {o.Vault}, "invite": {hex.EncodeToString(secret)}}.Encode()
	// Values.Encode already escaped nested URL characters. Avoid double-escaping percent signs.
	if err = present(u.String() + "#" + fragment); err != nil {
		return err
	}
	ticker := time.NewTicker(1200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return errors.New("browser invitation closed or expired")
		case <-ticker.C:
		}
		b, status, err := request(ctx, &o.Access, o.WriteToken, "GET", room+"/request", nil, 1024)
		if status == 404 {
			continue
		}
		if err != nil {
			return err
		}
		var req struct {
			Reader    string `json:"reader"`
			Proof     string `json:"proof"`
			LoginHash string `json:"login_hash,omitempty"`
		}
		if json.Unmarshal(b, &req) != nil || !validID(req.Reader) || !validID(req.Proof) || (req.LoginHash != "" && !validID(req.LoginHash)) {
			return errors.New("invalid pairing request")
		}
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte("rmcsv/link/browser\x00" + o.Vault + "\x00" + req.Reader))
		if req.LoginHash != "" {
			mac.Write([]byte("\x00" + req.LoginHash))
		}
		expected := mac.Sum(nil)
		got, _ := hex.DecodeString(req.Proof)
		if !hmac.Equal(got, expected) {
			return errors.New("browser invitation proof did not match")
		}
		code := fmt.Sprintf("%08d", binary.BigEndian.Uint32(expected[:4])%100000000)
		ok, err := approve(ctx, code)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("browser pairing canceled")
		}
		if ctx.Err() != nil {
			return errors.New("browser pairing expired")
		}
		grant, err := o.Grant(req.Reader)
		if err != nil {
			return err
		}
		data, err := json.Marshal(grant)
		if err != nil {
			return err
		}
		if req.LoginHash != "" {
			payload, err := json.Marshal(struct {
				TokenHash string       `json:"token_hash"`
				Grant     *vault.Grant `json:"grant"`
			}{req.LoginHash, grant})
			if err != nil {
				return err
			}
			if _, _, err = request(ctx, &o.Access, o.WriteToken, "PUT", "/readers/"+req.Reader, payload, 1024); err != nil {
				return fmt.Errorf("save approved reader login: %w", err)
			}
		}
		// A lost acknowledgement may leave a retrievable grant in the mailbox.
		// Retry the identical signed envelope, without granting a different key.
		for tries := 0; tries < 2; tries++ {
			if _, _, err = request(ctx, &o.Access, o.WriteToken, "PUT", room+"/grant", data, 1024); err == nil {
				granted = true
				return nil
			}
			if ctx.Err() != nil {
				break
			}
		}
		return fmt.Errorf("could not deliver browser approval: %w", err)
	}
}
