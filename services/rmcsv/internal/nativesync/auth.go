package nativesync

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"rmcsv/internal/endpoint"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"

	"github.com/golang-jwt/jwt/v5"
)

type devicePin struct {
	Account     string `json:"account"`
	ID          string `json:"device"`
	Description string `json:"description,omitempty"`
	Hash        string `json:"deviceTokenHash"`
}

type authState struct {
	Device       devicePin `json:"device"`
	PairHash     string    `json:"pairHash,omitempty"`
	PairExpires  int64     `json:"pairExpires,omitempty"`
	IgnoreConfig bool      `json:"ignoreConfig,omitempty"`
}

type Auth struct {
	stateDir, fallback, host string
	key                      []byte

	mu             sync.RWMutex
	pin            devicePin
	previousAccess string
	previousExpiry int64
}

func hashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func matches(token, hash string) bool {
	return token != "" && hmac.Equal([]byte(hashToken(token)), []byte(hash))
}

func cleanLabel(s string) bool {
	return len(s) <= 256 && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (s authState) Validate() error {
	p := s.Device
	if p.Hash != "" && (!wire.ValidID(p.Hash) || p.Account == "" || p.ID == "" || !cleanLabel(p.ID) || !cleanLabel(p.Account) || !cleanLabel(p.Description)) {
		return errors.New("invalid saved native pairing")
	}
	return nil
}

// The writer and the separate pair-code CLI serialize updates to one record.
// A successful exchange consumes its code in the same durable file update.
func withAuthState(dir string, edit func(*authState) error) error {
	path, unlock, err := endpoint.StateLock(filepath.Join(dir, "native-auth"), "native-auth")
	if err != nil {
		return err
	}
	defer unlock()
	var s authState
	if err := vault.Load(path, &s); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	before := s
	if err := edit(&s); err != nil {
		return err
	}
	if s != before {
		return vault.Save(path, &s)
	}
	return nil
}

func CreatePairCode(stateDir string) (string, error) {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	var code strings.Builder
	for range 8 {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		code.WriteByte(alphabet[n.Int64()])
	}
	err := withAuthState(stateDir, func(s *authState) error {
		s.PairHash = hashToken(code.String())
		s.PairExpires = time.Now().Add(5 * time.Minute).Unix()
		return nil
	})
	if err != nil {
		return "", err
	}
	return code.String(), nil
}

func NewAuth(ownerSecret, fallbackAccount, nativeHost, configFile, stateDir string) (*Auth, error) {
	if len(ownerSecret) < 32 || fallbackAccount == "" || !cleanLabel(fallbackAccount) || stateDir == "" {
		return nil, errors.New("invalid native endpoint identity")
	}
	host, err := url.Parse("https://" + nativeHost)
	if err != nil || host.Hostname() == "" || host.Host != nativeHost || host.Path != "" || host.User != nil || host.RawQuery != "" || host.Fragment != "" {
		return nil, errors.New("supply a TLS hostname and optional port for native discovery")
	}
	key, err := hkdf.Key(sha256.New, []byte(ownerSecret), nil, "rmcsv/tablet/native-auth/v1", 32)
	if err != nil {
		return nil, err
	}
	a := &Auth{fallback: fallbackAccount, host: nativeHost, stateDir: stateDir, key: key}
	err = withAuthState(stateDir, func(s *authState) error {
		a.pin = s.Device
		if s.IgnoreConfig || configFile == "" {
			return nil
		}
		device, access, err := stockCredentials(configFile)
		if err != nil {
			return err
		}
		if device == "" {
			return nil
		}
		if !matches(device, s.Device.Hash) {
			p, err := stockPin(device)
			if err != nil {
				return err
			}
			// The local native settings can renew this hardware's credential.
			// Changing cloud accounts requires an explicit new pairing.
			if s.Device.Hash != "" && (p.ID != s.Device.ID || p.Account != s.Device.Account) {
				return errors.New("the tablet has a different paired native account or device; verify the existing pairing before switching this vault")
			}
			s.Device, a.pin = p, p
			s.PairHash, s.PairExpires = "", 0
		}
		if matches(device, a.pin.Hash) && access != "" && access != device {
			c := settingsClaims(access)
			exp, _ := c.GetExpirationTime()
			nbf, _ := c.GetNotBefore()
			account, _ := c["sub"].(string)
			if account == "" {
				profile, _ := c["auth0-profile"].(map[string]any)
				account, _ = profile["UserID"].(string)
			}
			if exp != nil && exp.After(time.Now()) && (nbf == nil || !nbf.After(time.Now())) && c["device-id"] == a.pin.ID && account == a.pin.Account {
				a.previousAccess, a.previousExpiry = hashToken(access), exp.Unix()
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return a, nil
}

// Only called on the tablet owner's settings, never on a submitted token.
// The exact device token is pinned; external JWT signing keys stay external.
func settingsClaims(raw string) jwt.MapClaims {
	var claims jwt.MapClaims
	if len(raw) > 16384 {
		return nil
	}
	t, _, err := jwt.NewParser().ParseUnverified(raw, jwt.MapClaims{})
	if err == nil {
		claims, _ = t.Claims.(jwt.MapClaims)
	}
	return claims
}

func stockPin(raw string) (devicePin, error) {
	c := settingsClaims(raw)
	account, _ := c["auth0-userid"].(string)
	if account == "" {
		account, _ = c["sub"].(string)
	}
	id, _ := c["device-id"].(string)
	desc, _ := c["device-desc"].(string)
	p := devicePin{account, id, desc, hashToken(raw)}
	if err := (authState{Device: p}).Validate(); err != nil {
		return devicePin{}, errors.New("the existing tablet device token has no usable native identity")
	}
	return p, nil
}

func stockCredentials(configFile string) (device, access string, err error) {
	data, err := endpoint.ReadFile(configFile, 1<<20, false)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	defer clear(data)
	general := false
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			general = line == "[General]"
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !general || !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if strings.HasPrefix(v, "@ByteArray(") && strings.HasSuffix(v, ")") {
			v = v[len("@ByteArray(") : len(v)-1]
		}
		switch k {
		case "devicetoken":
			device = v
		case "UserToken":
			access = v
		}
	}
	return device, access, nil
}

func bearer(r *http.Request) string {
	h := r.Header.Values("Authorization")
	if len(h) != 1 || len(h[0]) > 16400 {
		return ""
	}
	kind, token, ok := strings.Cut(h[0], " ")
	if !ok || !strings.EqualFold(kind, "Bearer") || strings.ContainsAny(token, " \t\r\n") {
		return ""
	}
	return token
}

func (a *Auth) Account() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.pin.Account != "" {
		return a.pin.Account
	}
	return a.fallback
}

func (a *Auth) ScreenIdentity() (account, device string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.pin.Account, a.pin.ID
}

func (a *Auth) Authorized(r *http.Request) bool {
	token := bearer(r)
	if token == "" {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.pin.Hash == "" {
		return false
	}
	if time.Now().Unix() < a.previousExpiry && matches(token, a.previousAccess) {
		return true
	}
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return a.key, nil }, jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer("rM WebApp"), jwt.WithExpirationRequired())
	return err == nil && claims["rmcsv-use"] == "access" && claims["sub"] == a.pin.Account && claims["device-id"] == a.pin.ID && claims["jti"] == a.pin.Hash
}

func (a *Auth) pair(w http.ResponseWriter, r *http.Request) {
	var in struct{ Code, DeviceID, DeviceDesc string }
	if err := readJSON(w, r, 4096, &in); err != nil {
		failure(w, err)
		return
	}
	if len(in.Code) != 8 || in.DeviceID == "" || !cleanLabel(in.DeviceID) || !cleanLabel(in.DeviceDesc) {
		failure(w, ErrInvalid)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var token string
	var p devicePin
	err := withAuthState(a.stateDir, func(s *authState) error {
		if s.PairExpires <= time.Now().Unix() || !matches(strings.ToLower(in.Code), s.PairHash) {
			return errAuth
		}
		// A newly generated code also recovers an interrupted pairing whose
		// HTTP response was lost. Keep the old token valid until exchange.
		account := s.Device.Account
		if account == "" {
			account = a.fallback
		}
		claims := jwt.MapClaims{"aud": "api", "auth0-userid": account, "sub": account, "device-id": in.DeviceID, "device-desc": in.DeviceDesc, "jti": messageID(), "rmcsv-use": "device"}
		var err error
		token, err = jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(a.key)
		if err != nil {
			return err
		}
		p = devicePin{account, in.DeviceID, in.DeviceDesc, hashToken(token)}
		s.Device, s.PairHash, s.PairExpires, s.IgnoreConfig = p, "", 0, true
		return nil
	})
	if err != nil {
		authFailure(w, err)
		return
	}
	a.pin, a.previousAccess, a.previousExpiry = p, "", 0
	io.WriteString(w, token)
}

type nativeProfile struct {
	UserID, Email, Name, NickName, GivenName, FamilyName, Connection string
	EmailVerified, IsSocial                                          bool
	CreatedAt, UpdatedAt                                             time.Time
}

func (a *Auth) refresh(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	p := a.pin
	if !matches(bearer(r), p.Hash) {
		authFailure(w, errAuth)
		return
	}
	now := time.Now()
	claims := jwt.MapClaims{
		"sub": p.Account, "device-id": p.ID, "device-desc": p.Description, "jti": p.Hash,
		"auth0-profile": nativeProfile{UserID: p.Account, Email: p.Account, Name: p.Account, NickName: p.Account, EmailVerified: true, Connection: "Username-Password-Authentication"},
		"rmcsv-use":     "access", "iss": "rM WebApp", "level": "connect", "tectonic": "eu", "version": 10, "scopes": "docedit screenshare sync:tortoise",
		"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(3 * time.Hour).Unix(),
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(a.key)
	if err != nil {
		failure(w, err)
		return
	}
	io.WriteString(w, token)
}

var errAuth = errors.New("native authentication failed")

func authFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, errAuth) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	failure(w, err)
}

func (a *Auth) unpair(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	token := bearer(r)
	err := withAuthState(a.stateDir, func(s *authState) error {
		if !matches(token, s.Device.Hash) {
			return errAuth
		}
		*s = authState{IgnoreConfig: true}
		return nil
	})
	if err != nil {
		authFailure(w, err)
		return
	}
	a.pin, a.previousAccess, a.previousExpiry = devicePin{}, "", 0
	w.WriteHeader(http.StatusOK)
}

type socketAccountKey struct{}

func (a *Auth) Middleware(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token/json/2/device/new", a.pair)
	mux.HandleFunc("POST /token/json/2/user/new", a.refresh)
	mux.HandleFunc("POST /token/json/2/device/delete", a.unpair)
	mux.HandleFunc("POST /token/json/3/device/delete", a.unpair)
	discovery := func(w http.ResponseWriter, r *http.Request) {
		host := a.host
		if r.PathValue("service") == "blob-storage" {
			host = "https://" + host
		}
		writeJSON(w, map[string]string{"Host": host, "Status": "OK"}, false)
	}
	mux.HandleFunc("GET /discovery/v1/webapp", discovery)
	mux.HandleFunc("GET /service/json/1/{service}", discovery)
	mux.HandleFunc("GET /discovery/v1/endpoints", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"webapp": a.host, "notifications": a.host, "mqttbroker": ""}, false)
	})
	// A newly paired native account can open a socket without restarting this process.
	mux.HandleFunc("GET /notifications/ws/json/1", func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), socketAccountKey{}, a.Account())
		next.ServeHTTP(w, r.WithContext(ctx))
	})
	mux.Handle("/", next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			http.Error(w, "local connection required", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}
