package transport

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const (
	identityLimit  = 16 << 10
	envelopeLimit  = 64 << 10
	envelopePrefix = "rmcsv/desktop-identity/v1\x00"
)

// IdentityProtector seals a desktop keypair to the local device or user.
type IdentityProtector interface {
	Seal([]byte) ([]byte, error)
	Open([]byte) ([]byte, error)
}

func readIdentity(path string) ([]byte, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, nil, errors.New("identity must be a private regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) || current.Size() <= 0 || current.Size() > envelopeLimit {
		return nil, nil, errors.New("invalid identity file")
	}
	data := make([]byte, current.Size())
	if _, err := io.ReadFull(f, data); err != nil {
		clear(data)
		return nil, nil, err
	}
	return data, current, nil
}

func parseIdentity(data []byte) (tls.Certificate, error) {
	if len(data) > identityLimit {
		return tls.Certificate{}, errors.New("invalid identity size")
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return tls.Certificate{}, err
	}
	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() || len(pair.Certificate) != 1 {
		return tls.Certificate{}, errors.New("invalid identity")
	}
	return pair, nil
}

func generateIdentity() ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "reMarkable Clipboard"},
		NotBefore: now.Add(-24 * time.Hour), NotAfter: now.AddDate(20, 0, 0),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	defer clear(private)
	public := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	secret := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private})
	defer clear(secret)
	return append(public, secret...), nil
}

// Identity retains the tablet's native PEM file format.
func Identity(dir string, create bool) (tls.Certificate, error) {
	return identity(dir, create, nil)
}

// DesktopIdentity upgrades an existing PEM in place and only writes sealed keys.
func DesktopIdentity(dir string, create bool, protector IdentityProtector) (tls.Certificate, error) {
	if protector == nil {
		return tls.Certificate{}, errors.New("desktop identity protection unavailable")
	}
	return identity(dir, create, protector)
}

func identity(dir string, create bool, protector IdentityProtector) (tls.Certificate, error) {
	path := filepath.Join(dir, "identity.pem")
	pair, err := loadOrCreate(path, create, protector)
	if errors.Is(err, os.ErrExist) {
		// A concurrent first enrollment or upgrade won. Read its result once.
		return loadOrCreate(path, false, protector)
	}
	return pair, err
}

func loadOrCreate(path string, create bool, protector IdentityProtector) (tls.Certificate, error) {
	raw, previous, err := readIdentity(path)
	if errors.Is(err, os.ErrNotExist) && create {
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return tls.Certificate{}, err
		}
		raw, err = generateIdentity()
	}
	if err != nil {
		return tls.Certificate{}, err
	}
	defer clear(raw)
	if protector != nil && previous != nil {
		if sealed, ok := bytes.CutPrefix(raw, []byte(envelopePrefix)); ok {
			plain, err := protector.Open(sealed)
			if err != nil {
				return tls.Certificate{}, err
			}
			defer clear(plain)
			return parseIdentity(plain)
		}
		if !bytes.HasPrefix(raw, []byte("-----BEGIN CERTIFICATE-----")) {
			return tls.Certificate{}, errors.New("unknown desktop identity format")
		}
	}
	pair, err := parseIdentity(raw)
	if err != nil || (previous != nil && protector == nil) {
		return pair, err
	}
	data := raw
	if protector != nil {
		data, err = sealIdentity(raw, protector)
		if err != nil {
			return tls.Certificate{}, err
		}
	}
	if err := publishIdentity(path, data, previous); err != nil {
		return tls.Certificate{}, err
	}
	return pair, nil
}

// Verify restoration before replacing the only copy of an existing key.
func sealIdentity(raw []byte, protector IdentityProtector) ([]byte, error) {
	sealed, err := protector.Seal(raw)
	if err != nil {
		return nil, err
	}
	check, err := protector.Open(sealed)
	defer clear(check)
	if err != nil || !bytes.Equal(check, raw) || len(envelopePrefix)+len(sealed) > envelopeLimit {
		return nil, errors.New("cannot protect desktop identity")
	}
	return append([]byte(envelopePrefix), sealed...), nil
}

func publishIdentity(path string, data []byte, previous os.FileInfo) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".identity-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err = temp.Write(data); err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if previous == nil {
		err = os.Link(temp.Name(), path)
	} else {
		current, statErr := os.Lstat(path)
		if statErr != nil {
			return statErr
		}
		if !os.SameFile(previous, current) {
			return os.ErrExist
		}
		err = os.Rename(temp.Name(), path)
	}
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		d, err := os.Open(dir)
		if err != nil {
			return err
		}
		defer d.Close()
		return d.Sync()
	}
	return nil
}
