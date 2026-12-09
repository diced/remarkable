package transport

import (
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

func readIdentity(path string) (tls.Certificate, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return tls.Certificate{}, err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return tls.Certificate{}, errors.New("identity must be a private regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return tls.Certificate{}, err
	}
	defer f.Close()
	const limit = 16 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return tls.Certificate{}, errors.New("cannot read identity")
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
	public := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return append(public, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private})...), nil
}

// Identity publishes a complete keypair without replacing an existing identity,
// including when two processes enroll for the first time concurrently.
func Identity(dir string, create bool) (tls.Certificate, error) {
	path := filepath.Join(dir, "identity.pem")
	pair, err := readIdentity(path)
	if !create || !errors.Is(err, os.ErrNotExist) {
		return pair, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return tls.Certificate{}, err
	}
	data, err := generateIdentity()
	if err != nil {
		return tls.Certificate{}, err
	}
	temp, err := os.CreateTemp(dir, ".identity-*")
	if err != nil {
		return tls.Certificate{}, err
	}
	defer os.Remove(temp.Name())
	if _, err = temp.Write(data); err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil {
		return tls.Certificate{}, err
	}
	if closeErr != nil {
		return tls.Certificate{}, closeErr
	}
	if err = os.Link(temp.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return tls.Certificate{}, err
	}
	if runtime.GOOS != "windows" {
		d, err := os.Open(dir)
		if err != nil {
			return tls.Certificate{}, err
		}
		defer d.Close()
		if err = d.Sync(); err != nil {
			return tls.Certificate{}, err
		}
	}
	return readIdentity(path)
}
