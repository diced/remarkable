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
	uploadScope    = "pdf:upload" // pre-existing grants only
	connectScope   = "rmcsv:connect"
	flowCookie     = "__Host-rmcsv-chatgpt"
	accessLifetime = time.Hour
)

type mcpService struct {
	cache    shareCache
	exports  exportStore
	progress sync.Map
	store    *Store
	origin   string
	client   *http.Client
	uploads  chan struct{}

	mu            sync.Mutex
	flows         map[string]mcpFlow
	clientChecked time.Time
	refreshing    sync.Map // vault IDs publishing full shares or pruning their chunks
}

type mcpFlow struct {
	expires                   time.Time
	state, challenge, browser string
	vault, scope              string
	grant                     mcpGrant
	snapshot                  []byte
}

// The reader credential, vault keys and plaintext share capability never go
// into a grant file. The capability is unwrapped only for a live token.
type mcpGrant struct {
	Resource                           string
	Recipient                          string
	AccessHash, RefreshHash            string
	AccessUntil, RefreshUntil          time.Time
	Used                               []string
	Mode, Connection, SnapshotID       string
	AutoProof, AutoHead, AutoSelection string
	AutoInk                            string
	AutoProjection                     int
	All                                bool
	Updated                            int64
	AccessBox, RefreshBox              []byte
	capability                         []byte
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
			"scopes_supported":                               []string{connectScope},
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
		"scopes_supported":      []string{connectScope},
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
		(p.Get("scope") == "" || p.Get("scope") == connectScope || p.Get("scope") == uploadScope)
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
	// A second authorization (for example a mobile browser reopening a
	// link) must not replace the first request's still-valid browser cookie.
	existing, _ := r.Cookie(flowCookie)
	m.mu.Lock()
	now := time.Now()
	for key, flow := range m.flows {
		if !flow.expires.After(now) {
			delete(m.flows, key)
		} else if existing != nil && wire.ValidID(existing.Value) && existing.Value == flow.browser {
			browser = existing.Value
		}
	}
	if len(m.flows) >= 256 {
		m.mu.Unlock()
		http.Error(w, "Busy", 429)
		return
	}
	m.flows[id] = mcpFlow{expires: now.Add(10 * time.Minute), scope: q.Get("scope"), browser: browser, state: q.Get("state"), challenge: q.Get("code_challenge")}
	m.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: flowCookie, Value: browser, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 600})
	target := m.origin + "/?connect_chatgpt=" + id
	if q.Get("scope") == uploadScope {
		// The current consent screen cannot issue its broader permissions
		// in a cached PDF-only flow. Explain before asking for a password.
		target += "&chatgpt_scope=pdf"
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

type chatApproval struct {
	Request, Vault, Recipient    string
	Mode, Connection, Capability string
	AutoProof                    string
	All                          bool
	// Explicit zero keeps access until disconnect. A missing duration must
	// never accidentally create an unlimited grant.
	Expires  *int64
	Snapshot []byte
}

func (m *mcpService) approvedGrant(in chatApproval) (mcpGrant, error) {
	g := mcpGrant{Resource: m.resource(), Recipient: in.Recipient, Mode: in.Mode, Connection: in.Connection}
	if in.AutoProof != "" {
		if !g.shared() || !wire.ValidID(in.AutoProof) {
			return g, errInvalid
		}
		g.AutoProof = in.AutoProof
	}
	if in.All && !g.autoRefresh() {
		return g, errInvalid
	}
	g.All = in.All
	if in.Mode == "" && in.Connection == "" && len(in.Snapshot) == 0 && in.Capability == "" && in.Expires == nil {
		// A sign-in already in progress in a previous reader can grant only
		// the old PDF permission and its original 30-day lifetime.
		g.RefreshUntil = time.Now().Add(30 * 24 * time.Hour)
		return g, nil
	}
	if in.Expires == nil || !wire.ValidID(g.Connection) || (!g.shared() && g.Mode != "create") {
		return g, errInvalid
	}
	if expires := *in.Expires; expires != 0 {
		g.RefreshUntil = time.Unix(expires, 0).UTC()
		if expires <= time.Now().Unix() || expires > time.Now().Add(366*24*time.Hour).Unix() {
			return g, errInvalid
		}
	}
	if g.shared() {
		key, err := wire.DecodeID(in.Capability)
		if err != nil {
			return g, errInvalid
		}
		g.capability = key
		share, err := g.openSnapshot(in.Vault, in.Snapshot)
		if err != nil {
			return g, errInvalid
		}
		share.ClearPages()
	} else if in.Capability != "" || len(in.Snapshot) > 0 {
		return g, errInvalid
	}
	return g, nil
}

func (m *mcpService) approve(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, reason string) {
		replyJSON(w, status, map[string]string{"error": reason})
	}
	cookie, err := r.Cookie(flowCookie)
	if r.Method != "POST" || r.Header.Get("Origin") != m.origin || bearer(r) == "" {
		fail(403, "authorization_required")
		return
	}
	if err != nil || !wire.ValidID(cookie.Value) {
		fail(403, "browser_required")
		return
	}
	// A large page share requires a matching, unexpired browser flow.
	m.mu.Lock()
	started := false
	for _, flow := range m.flows {
		if flow.browser == cookie.Value && flow.expires.After(time.Now()) {
			started = true
			break
		}
	}
	m.mu.Unlock()
	if !started {
		fail(400, "request_expired")
		return
	}
	select {
	case m.uploads <- struct{}{}:
		defer func() { <-m.uploads }()
	default:
		http.Error(w, "Busy", 429)
		return
	}
	var in chatApproval
	if err := decodeRecord(r.Body, maxShareRequest, &in); err != nil {
		respondError(w, err)
		return
	}
	if !wire.ValidID(in.Vault) || !wire.ValidID(in.Recipient) || m.store.authorized(in.Vault, bearer(r), false) != nil {
		fail(403, "authorization_required")
		return
	}
	if _, err := m.store.latest(in.Vault); err != nil {
		respondError(w, err)
		return
	}
	grant, err := m.approvedGrant(in)
	if err != nil {
		fail(400, "invalid_share")
		return
	}
	code := randomID()
	m.mu.Lock()
	flow, ok := m.flows[in.Request]
	if !ok || !flow.expires.After(time.Now()) || flow.browser != cookie.Value {
		m.mu.Unlock()
		fail(400, "request_expired")
		return
	}
	if flow.scope != "" && flow.scope != grant.scope() {
		m.mu.Unlock()
		// Never issue broader permissions under an old PDF-only request.
		fail(400, "scope_changed")
		return
	}
	pending := len(in.Snapshot)
	for _, other := range m.flows {
		pending += len(other.snapshot)
	}
	if pending > 3*maxShareBox {
		m.mu.Unlock()
		http.Error(w, "Busy", 429)
		return
	}
	delete(m.flows, in.Request)
	flow.vault, flow.browser, flow.grant, flow.snapshot = in.Vault, "", grant, in.Snapshot
	flow.expires = time.Now().Add(time.Minute)
	m.flows[code] = flow
	m.mu.Unlock()
	time.AfterFunc(time.Minute, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		clear(m.flows[code].grant.capability)
		delete(m.flows, code)
	})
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
		(grant.mode() == "pdf" && grant.RefreshUntil.IsZero()) ||
		(grant.mode() != "pdf" && (!wire.ValidID(grant.Connection) || (grant.Mode != "create" && !grant.shared()))) ||
		(grant.shared() && !wire.ValidID(grant.SnapshotID)) || (grant.All && !grant.autoRefresh()) {
		return grant, errUnauthorized
	}
	if !grant.RefreshUntil.IsZero() && !grant.RefreshUntil.After(time.Now()) {
		// Expiry always denies access, even if storage cleanup needs a retry.
		_ = m.revokeGrant(vault)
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
	if r.Method != "GET" && r.Header.Get("Origin") != m.origin {
		http.Error(w, "Forbidden", 403)
		return
	}
	var update struct {
		Connection string
		Snapshot   []byte
		AutoProof  string
		All        bool
		Recheck    bool
	}
	if r.Method == "PUT" {
		select {
		case m.uploads <- struct{}{}:
			defer func() { <-m.uploads }()
		default:
			http.Error(w, "Busy", 429)
			return
		}
		if decodeRecord(r.Body, maxShareRequest, &update) != nil || !wire.ValidID(update.Connection) {
			http.Error(w, "Invalid connection", 400)
			return
		}
		if update.Recheck {
			// Rechecking existing files never proposes new sharing settings.
			if update.All || update.AutoProof != "" || update.Snapshot != nil {
				http.Error(w, "Invalid recheck", 400)
				return
			}
		} else if ((update.AutoProof != "" || update.All) && !wire.ValidID(update.AutoProof)) ||
			len(update.Snapshot) < 28 || len(update.Snapshot) > maxShareBox {
			http.Error(w, "Invalid snapshot", 400)
			return
		}
	}
	if r.Method == "DELETE" {
		m.mu.Lock()
		defer m.mu.Unlock()
	}
	mu := m.store.stripe(vault)
	mu.Lock()
	defer mu.Unlock()
	switch r.Method {
	case "GET":
		g, err := m.loadGrant(vault)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errUnauthorized) {
			replyJSON(w, 200, map[string]bool{"connected": false, "auto": false, "all": false})
			return
		}
		if err != nil {
			respondError(w, err)
			return
		}
		replyJSON(w, 200, map[string]any{
			"connected": true, "mode": g.mode(), "expires": g.expires(), "connection": g.Connection,
			"updated": g.Updated, "auto": g.autoRefresh(), "all": g.All,
			"preparing": g.All && g.AutoHead == "", "canRecheck": g.canRecheck(),
			"inventoryPending": g.canRecheck() && g.needsInventory(),
		})
	case "PUT":
		g, err := m.loadGrant(vault)
		if err != nil || !g.shared() || g.Connection != update.Connection || (update.Recheck && !g.canRecheck()) {
			http.Error(w, "Connection changed", 409)
			return
		}
		if update.Recheck || (g.All && update.All && g.AutoHead != "") {
			// No selection changed. Keep the tablet-authenticated snapshot
			// and its proof readable while asking the tablet to refresh.
			// Never attach the new browser proof to the old ciphertext.
			g.AutoInk, g.AutoSelection = "", randomID()
			if err = m.saveGrant(vault, &g, nil); err != nil {
				respondError(w, err)
				return
			}
			m.store.wakeTablet(vault)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// The browser re-encrypts the snapshot for the existing grant. This
		// endpoint cannot decrypt the contents or grant broader permissions.
		// Consent applies only to this ciphertext. Omission opts back out.
		g.AutoProof, g.AutoHead, g.All = update.AutoProof, "", update.All
		g.AutoInk = ""
		if err = m.saveGrant(vault, &g, update.Snapshot); err != nil {
			respondError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "DELETE":
		for code, flow := range m.flows {
			if flow.vault == vault {
				delete(m.flows, code)
			}
		}
		if err := m.revokeGrant(vault); err != nil {
			respondError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		methodError(w, "GET, PUT, DELETE")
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
	var snapshot []byte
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
		grant, snapshot = flow.grant, flow.snapshot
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
				if err := m.revokeGrant(vault); err != nil {
					respondError(w, err)
					return
				}
			}
			fail()
			return
		}
		if err := grant.unwrapCapability(p.Get("refresh_token"), grant.RefreshBox); err != nil {
			fail()
			return
		}
		// Keep a rolling replay-detection window. Older credentials stay
		// invalid even for connections with no fixed end date.
		if len(grant.Used) >= 1024 {
			grant.Used = grant.Used[len(grant.Used)-1023:]
		}
		grant.Used = append(grant.Used, digest)
	}
	defer clear(grant.capability)
	if (p.Get("scope") != "" && p.Get("scope") != grant.scope()) || (!grant.RefreshUntil.IsZero() && !grant.RefreshUntil.After(time.Now())) {
		fail()
		return
	}
	access, refresh := vault+"."+randomID(), vault+"."+randomID()
	grant.AccessHash, grant.RefreshHash = tokenHash(access), tokenHash(refresh)
	grant.AccessUntil = time.Now().Add(accessLifetime)
	if !grant.RefreshUntil.IsZero() && grant.AccessUntil.After(grant.RefreshUntil) {
		grant.AccessUntil = grant.RefreshUntil
	}
	var err error
	grant.AccessBox, err = grant.wrapCapability(access)
	if err == nil {
		grant.RefreshBox, err = grant.wrapCapability(refresh)
	}
	if err != nil || m.saveGrant(vault, &grant, snapshot) != nil {
		http.Error(w, "Could not save grant", 503)
		return
	}
	replyJSON(w, 200, map[string]any{
		"access_token":  access,
		"refresh_token": refresh,
		"token_type":    "Bearer",
		"expires_in":    int(time.Until(grant.AccessUntil).Seconds()),
		"scope":         grant.scope(),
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
	if err := grant.unwrapCapability(token, grant.AccessBox); err != nil {
		return nil, auth.ErrInvalidToken
	}
	return &auth.TokenInfo{UserID: vault, Expiration: grant.AccessUntil, Scopes: []string{grant.scope()},
		Extra: map[string]any{"grant": grant}}, nil
}
