package relay

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"

	"rmcsv/internal/wire"
)

// Only ChatGPT's production public client is supported. Pin the client metadata
// URL and redirect together. Never fetch a client-supplied URL.
const (
	chatClient     = "https://chatgpt.com/oauth/client.json"
	chatCallback   = "https://chatgpt.com/connector_platform_oauth_redirect"
	uploadScope    = "pdf:upload"
	flowCookie     = "__Host-rmcsv-chatgpt"
	accessLifetime = time.Hour
)

type mcpService struct {
	store   *Store
	origin  string
	client  *http.Client
	uploads chan struct{}

	mu            sync.Mutex
	flows         map[string]mcpFlow
	clientChecked time.Time
}

type mcpFlow struct {
	expires                   time.Time
	state, challenge, browser string
	vault, recipient          string
}

// The only persistent client-specific data is a public upload recipient and
// revocable OAuth grant. No reader credential, private key or PDF is stored here.
type mcpGrant struct {
	Resource                  string
	Recipient                 string
	AccessHash, RefreshHash   string
	AccessUntil, RefreshUntil time.Time
	Used                      []string
}

func tokenHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (m *mcpService) resource() string { return m.origin + "/mcp" }
func (m *mcpService) grantPath(vault string) string {
	return filepath.Join(m.store.vaultDir(vault), "chatgpt.json")
}

func replyJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func (m *mcpService) metadata(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodError(w, "GET")
		return
	}
	if r.URL.Path == "/.well-known/oauth-authorization-server" {
		replyJSON(w, 200, map[string]any{
			"issuer":                                         m.origin,
			"authorization_endpoint":                         m.resource() + "/authorize",
			"token_endpoint":                                 m.resource() + "/token",
			"scopes_supported":                               []string{uploadScope},
			"response_types_supported":                       []string{"code"},
			"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
			"token_endpoint_auth_methods_supported":          []string{"none"},
			"code_challenge_methods_supported":               []string{"S256"},
			"authorization_response_iss_parameter_supported": true,
			"client_id_metadata_document_supported":          true,
		})
		return
	}
	replyJSON(w, 200, map[string]any{
		"resource":              m.resource(),
		"authorization_servers": []string{m.origin},
		"scopes_supported":      []string{uploadScope},
	})
}

func (m *mcpService) checkClient(ctx context.Context) bool {
	m.mu.Lock()
	ok := time.Now().Before(m.clientChecked)
	m.mu.Unlock()
	if ok {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, chatClient, nil)
	res, err := m.client.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var doc struct {
		Client    string   `json:"client_id"`
		Callbacks []string `json:"redirect_uris"`
		Methods   []string `json:"token_endpoint_auth_methods_supported"`
		Method    string   `json:"token_endpoint_auth_method"`
	}
	if res.StatusCode != 200 || json.NewDecoder(http.MaxBytesReader(nil, res.Body, 64<<10)).Decode(&doc) != nil ||
		doc.Client != chatClient || !slices.Contains(doc.Callbacks, chatCallback) ||
		!(slices.Contains(doc.Methods, "none") || (len(doc.Methods) == 0 && doc.Method == "none")) {
		return false
	}
	m.mu.Lock()
	m.clientChecked = time.Now().Add(time.Hour)
	m.mu.Unlock()
	return true
}

func (m *mcpService) validParams(p url.Values) bool {
	for _, values := range p {
		if len(values) != 1 {
			return false
		}
	}
	return p.Get("client_id") == chatClient && p.Get("resource") == m.resource() &&
		(p.Get("scope") == "" || p.Get("scope") == uploadScope)
}

func (m *mcpService) authorize(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	challenge, decodeErr := base64.RawURLEncoding.Strict().DecodeString(q.Get("code_challenge"))
	if r.Method != "GET" || err != nil || !m.validParams(q) || q.Get("redirect_uri") != chatCallback ||
		q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || decodeErr != nil ||
		len(challenge) != 32 || q.Get("state") == "" || len(q.Get("state")) > 2048 {
		http.Error(w, "Invalid ChatGPT authorization request", 400)
		return
	}
	if !m.checkClient(r.Context()) {
		http.Error(w, "Could not verify the ChatGPT client", 503)
		return
	}
	id, browser := randomID(), randomID()
	m.mu.Lock()
	now := time.Now()
	for key, flow := range m.flows {
		if !flow.expires.After(now) {
			delete(m.flows, key)
		}
	}
	if len(m.flows) >= 256 {
		m.mu.Unlock()
		http.Error(w, "Busy", 429)
		return
	}
	m.flows[id] = mcpFlow{expires: now.Add(10 * time.Minute), browser: browser, state: q.Get("state"), challenge: q.Get("code_challenge")}
	m.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: flowCookie, Value: browser, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 600})
	http.Redirect(w, r, m.origin+"/?connect_chatgpt="+id, http.StatusSeeOther)
}

func (m *mcpService) approve(w http.ResponseWriter, r *http.Request) {
	var in struct{ Request, Vault, Recipient string }
	cookie, err := r.Cookie(flowCookie)
	if r.Method != "POST" || r.Header.Get("Origin") != m.origin || err != nil || decodeRecord(r.Body, 4096, &in) != nil ||
		!wire.ValidID(in.Vault) || !wire.ValidID(in.Recipient) || m.store.authorized(in.Vault, bearer(r), false) != nil {
		http.Error(w, "Authorization required", 403)
		return
	}
	if _, err := m.store.latest(in.Vault); err != nil {
		respondError(w, err)
		return
	}
	code := randomID()
	m.mu.Lock()
	flow, ok := m.flows[in.Request]
	if !ok || !flow.expires.After(time.Now()) || flow.browser == "" || flow.browser != cookie.Value {
		m.mu.Unlock()
		http.Error(w, "ChatGPT request expired", 400)
		return
	}
	delete(m.flows, in.Request)
	flow.vault, flow.recipient, flow.browser = in.Vault, in.Recipient, ""
	flow.expires = time.Now().Add(time.Minute)
	m.flows[code] = flow
	m.mu.Unlock()
	redirect := chatCallback + "?" + url.Values{"code": {code}, "state": {flow.state}, "iss": {m.origin}}.Encode()
	replyJSON(w, 200, map[string]string{"redirect": redirect})
}

// Call under the vault stripe. The token type, resource and expiry are
// checked independently on refresh and on every protected MCP request.
func (m *mcpService) loadGrant(vault string) (mcpGrant, error) {
	var grant mcpGrant
	b, err := readSmall(m.grantPath(vault), 128<<10)
	if err != nil {
		return grant, err
	}
	if json.Unmarshal(b, &grant) != nil || !wire.ValidID(grant.Recipient) || grant.Resource != m.resource() ||
		!grant.RefreshUntil.After(time.Now()) {
		return grant, errUnauthorized
	}
	return grant, nil
}

func (m *mcpService) connection(w http.ResponseWriter, r *http.Request) {
	vault := r.URL.Query().Get("vault")
	if !wire.ValidID(vault) || m.store.authorized(vault, bearer(r), false) != nil {
		http.Error(w, "Authorization required", 403)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mu := m.store.stripe(vault)
	mu.Lock()
	defer mu.Unlock()
	switch r.Method {
	case "GET":
		_, err := m.loadGrant(vault)
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errUnauthorized) {
			respondError(w, err)
			return
		}
		replyJSON(w, 200, map[string]bool{"connected": err == nil})
	case "DELETE":
		if r.Header.Get("Origin") != m.origin {
			http.Error(w, "Forbidden", 403)
			return
		}
		for code, flow := range m.flows {
			if flow.vault == vault {
				delete(m.flows, code)
			}
		}
		if err := removeOptional(m.grantPath(vault)); err != nil {
			respondError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		methodError(w, "GET, DELETE")
	}
}

var verifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func tokenVault(token string) string {
	vault, secret, _ := strings.Cut(token, ".")
	if !wire.ValidID(vault) || !wire.ValidID(secret) {
		return ""
	}
	return vault
}

func (m *mcpService) token(w http.ResponseWriter, r *http.Request) {
	fail := func() { replyJSON(w, 400, map[string]string{"error": "invalid_grant"}) }
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if r.Method != "POST" || r.URL.RawQuery != "" || r.ParseForm() != nil || !m.validParams(r.PostForm) {
		fail()
		return
	}
	p := r.PostForm
	var vault string
	var grant mcpGrant
	// Serialize code exchange with disconnect until the grant is committed.
	m.mu.Lock()
	defer m.mu.Unlock()
	switch p.Get("grant_type") {
	case "authorization_code":
		code := p.Get("code")
		flow, ok := m.flows[code]
		v := p.Get("code_verifier")
		sum := sha256.Sum256([]byte(v))
		if !ok || flow.vault == "" || !flow.expires.After(time.Now()) || p.Get("redirect_uri") != chatCallback ||
			!verifierPattern.MatchString(v) || base64.RawURLEncoding.EncodeToString(sum[:]) != flow.challenge {
			fail()
			return
		}
		delete(m.flows, code)
		vault = flow.vault
		grant = mcpGrant{Resource: m.resource(), Recipient: flow.recipient, RefreshUntil: time.Now().Add(30 * 24 * time.Hour)}
	case "refresh_token":
		vault = tokenVault(p.Get("refresh_token"))
		if vault == "" {
			fail()
			return
		}
	default:
		fail()
		return
	}
	mu := m.store.stripe(vault)
	mu.Lock()
	defer mu.Unlock()
	if p.Get("grant_type") == "refresh_token" {
		var err error
		grant, err = m.loadGrant(vault)
		if err != nil {
			fail()
			return
		}
		digest := tokenHash(p.Get("refresh_token"))
		if subtle.ConstantTimeCompare([]byte(digest), []byte(grant.RefreshHash)) != 1 {
			// Replay of a previously used refresh token revokes this grant.
			if slices.Contains(grant.Used, digest) {
				if err := removeOptional(m.grantPath(vault)); err != nil {
					respondError(w, err)
					return
				}
			}
			fail()
			return
		}
		if len(grant.Used) >= 1024 {
			fail()
			return
		}
		grant.Used = append(grant.Used, digest)
	}
	access, refresh := vault+"."+randomID(), vault+"."+randomID()
	grant.AccessHash, grant.RefreshHash = tokenHash(access), tokenHash(refresh)
	grant.AccessUntil = time.Now().Add(accessLifetime)
	if grant.AccessUntil.After(grant.RefreshUntil) {
		grant.AccessUntil = grant.RefreshUntil
	}
	b, err := json.Marshal(grant)
	if err != nil || writeAtomic(m.grantPath(vault), b) != nil {
		http.Error(w, "Could not save grant", 503)
		return
	}
	replyJSON(w, 200, map[string]any{
		"access_token":  access,
		"refresh_token": refresh,
		"token_type":    "Bearer",
		"expires_in":    int(time.Until(grant.AccessUntil).Seconds()),
		"scope":         uploadScope,
	})
}

func (m *mcpService) verifyToken(_ context.Context, token string, r *http.Request) (*auth.TokenInfo, error) {
	vault := tokenVault(token)
	if vault == "" || len(r.Header.Values("Authorization")) != 1 {
		return nil, auth.ErrInvalidToken
	}
	mu := m.store.stripe(vault)
	mu.Lock()
	grant, err := m.loadGrant(vault)
	mu.Unlock()
	if err != nil || subtle.ConstantTimeCompare([]byte(tokenHash(token)), []byte(grant.AccessHash)) != 1 {
		return nil, auth.ErrInvalidToken
	}
	return &auth.TokenInfo{UserID: vault, Expiration: grant.AccessUntil, Scopes: []string{uploadScope},
		Extra: map[string]any{"grant": grant}}, nil
}
