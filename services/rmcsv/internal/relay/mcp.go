package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"rmcsv/internal/wire"
)

// WithMCP mounts the connector, OAuth and the tablet's share refresh route.
// An empty origin keeps the normal website and API unchanged.
func (s *Store) WithMCP(origin string, next http.Handler) (http.Handler, error) {
	if origin == "" {
		return next, nil
	}
	if !validReaderOrigin(origin) || !strings.HasPrefix(origin, "https://") {
		return nil, errors.New("RMCSV_MCP_ORIGIN must be an exact HTTPS origin without a path")
	}
	service := &mcpService{
		store: s, origin: origin, uploads: make(chan struct{}, 2), flows: make(map[string]mcpFlow),
		client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	return service.handler(next), nil
}

func chatTool(name, title, description string, readOnly, file bool) *mcp.Tool {
	meta := mcp.Meta{"securitySchemes": []any{map[string]any{"type": "oauth2", "scopes": []string{connectScope}}}}
	if file {
		meta["openai/fileParams"] = []string{"file"}
	}
	return &mcp.Tool{Name: name, Title: title, Description: description, Meta: meta,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly, DestructiveHint: new(false), OpenWorldHint: new(false)}}
}

// Keep the original tool list and permissions for existing PDF connections.
// A new OAuth consent is required for each broader set of permissions.
func (m *mcpService) toolServer(mode string) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "rmcsv", Version: "2.0.0"}, &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{}})
	pdf := chatTool("upload_pdf", "Send a PDF to reMarkable", "Send one PDF (up to 64 MiB) to the user's reMarkable via rmcsv when explicitly requested. Each call creates a new copy. Ask which file if unclear. Success means queued. The tablet checks the folder on sync.", false, true)
	if mode == "pdf" {
		pdf.Meta["securitySchemes"] = []any{map[string]any{"type": "oauth2", "scopes": []string{uploadScope}}}
	}
	mcp.AddTool(server, pdf, m.uploadPDF)
	if mode != "pdf" {
		m.addCreateTools(server)
		m.addLibraryTools(server, mode)
	}
	return server
}

type mcpWatchKey struct{}
type mcpRequestKey struct{}

// The SDK replaces Cache-Control when it selects JSON or event-stream mode.
// Keep its no-transform directive, but don't let caches retain tool results.
type mcpResponse struct {
	http.ResponseWriter
	started bool
}

func (w *mcpResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *mcpResponse) WriteHeader(status int) {
	if !w.started {
		w.Header().Set("Cache-Control", "no-store, no-transform")
		w.started = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *mcpResponse) Write(p []byte) (int, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// The SDK detaches the HTTP context for resumable calls. These stateless
// reads cannot resume, so keep the SDK context and also stop on disconnect.
// Shared cache jobs continue while another caller is waiting.
func stopOnDisconnect[I, O any](read mcp.ToolHandlerFor[I, O]) mcp.ToolHandlerFor[I, O] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in I) (*mcp.CallToolResult, O, error) {
		if request, ok := ctx.Value(mcpRequestKey{}).(context.Context); ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(request, cancel)
			defer stop()
			if request.Err() != nil {
				cancel()
			}
		}
		return read(ctx, req, in)
	}
}

func (m *mcpService) handler(next http.Handler) http.Handler {
	origin, _ := url.Parse(m.origin)
	servers := make(map[string]*mcp.Server)
	for _, mode := range []string{"pdf", "create", "catalog", "organize"} {
		servers[mode] = m.toolServer(mode)
	}
	transport := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		grant := auth.TokenInfoFromContext(r.Context()).Extra["grant"].(mcpGrant)
		return servers[grant.mode()]
	}, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 64 << 10,
		// The listener may be on loopback behind the TLS proxy. Check the exact
		// configured external Host for every request below.
		DisableLocalhostProtection: true,
	})
	protected := auth.RequireBearerToken(m.verifyToken, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: m.origin + "/.well-known/oauth-protected-resource/mcp",
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		transport.ServeHTTP(&mcpResponse{ResponseWriter: w}, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var serve http.HandlerFunc
		path := r.URL.EscapedPath()
		switch path {
		case "/mcp":
			ctx := r.Context()
			r = r.WithContext(context.WithValue(ctx, mcpRequestKey{}, ctx))
			serve = protected.ServeHTTP
		case "/mcp/authorize":
			serve = m.authorize
		case "/mcp/token":
			serve = m.token
		case "/mcp/approve":
			serve = m.approve
		case "/mcp/connection":
			serve = m.connection
		case "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server":
			serve = m.metadata
		default:
			if strings.HasPrefix(path, "/mcp/exports/") {
				serve = m.downloadPDF
				break
			}
			// The native /v2 client may use a different address from the
			// public OAuth origin. Keep this route off the browser allowlist.
			if native, ok := strings.CutPrefix(path, "/v2/vaults/"); ok {
				vault, route, _ := strings.Cut(native, "/")
				if route == "chatgpt" || strings.HasPrefix(route, "chatgpt/") {
					m.tabletRefresh(w, r, vault, strings.TrimPrefix(route, "chatgpt"))
					return
				}
				if strings.HasPrefix(route, "proposals/watch/") {
					r = r.WithContext(context.WithValue(r.Context(), mcpWatchKey{}, m))
				}
			}
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		if !strings.EqualFold(r.Host, origin.Host) || len(r.Header.Values("Origin")) > 1 || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != m.origin) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		serve(w, r)
	})
}

// ChatGPT resolves a conversation file to a short-lived download URL. Keep the
// four fields and their required/optional split in sync with openai/fileParams.
type chatFile struct {
	URL  string `json:"download_url"`
	ID   string `json:"file_id"`
	MIME string `json:"mime_type,omitempty"`
	Name string `json:"file_name,omitempty"`
}

type uploadInput struct {
	File   chatFile `json:"file" jsonschema:"One PDF attached or available in this conversation."`
	Title  string   `json:"title,omitempty" jsonschema:"Optional document title. Defaults to the filename without .pdf."`
	Folder string   `json:"folder,omitempty" jsonschema:"Existing case-sensitive folder path relative to My files, such as Work/Inbox. Omit for My files."`
}

type uploadResult struct {
	Status     string `json:"status"`
	Title      string `json:"title"`
	Folder     string `json:"folder"`
	ChangeID   string `json:"change_id,omitempty" jsonschema:"Use with get_sync_status to check this queued creation."`
	ExpectedID string `json:"expected_id,omitempty" jsonschema:"Expected document or folder ID after the tablet accepts this change."`
}

func (m *mcpService) beginCreate(ctx context.Context, req *mcp.CallToolRequest, pdf bool) (context.Context, func(), string, mcpGrant, error) {
	if req.Extra == nil || req.Extra.TokenInfo == nil {
		return ctx, nil, "", mcpGrant{}, errUnauthorized
	}
	info := req.Extra.TokenInfo
	grant, ok := info.Extra["grant"].(mcpGrant)
	if !ok || (!pdf && grant.mode() == "pdf") {
		return ctx, nil, "", mcpGrant{}, errUnauthorized
	}
	select {
	case m.uploads <- struct{}{}:
	default:
		return ctx, nil, "", mcpGrant{}, errors.New("another upload is in progress, try again shortly")
	}
	ctx, cancel := context.WithTimeout(ctx, 110*time.Second)
	return ctx, func() { cancel(); <-m.uploads }, info.UserID, grant, nil
}

func (m *mcpService) uploadPDF(ctx context.Context, req *mcp.CallToolRequest, in uploadInput) (*mcp.CallToolResult, uploadResult, error) {
	ctx, done, vault, grant, err := m.beginCreate(ctx, req, true)
	if err != nil {
		return nil, uploadResult{}, err
	}
	defer done()
	title := in.Title
	if title == "" {
		title = in.File.Name
	}
	if title == "" {
		title = "Document"
	}
	if len(title) >= 4 && strings.EqualFold(title[len(title)-4:], ".pdf") {
		title = title[:len(title)-4]
	}
	pdf, err := downloadPDF(ctx, m.client, in.File)
	if err != nil {
		return nil, uploadResult{}, err
	}
	defer clear(pdf)
	result, err := m.queueCreate(ctx, vault, grant, title, in.Folder, "pdf", pdf)
	return nil, result, err
}

var invalidPDF = errors.New("choose a complete PDF of up to 64 MiB")

func (m *mcpService) queueCreate(ctx context.Context, vault string, grant mcpGrant, title, folder, format string, payload []byte) (uploadResult, error) {
	if !wire.ValidChangeTitle(title) || !wire.ValidMCPFolder(folder) {
		return uploadResult{}, errors.New("use a title without slashes up to 512 UTF-8 bytes and an existing folder path relative to My files")
	}
	if grant.mode() == "pdf" && format != "pdf" {
		return uploadResult{}, errUnauthorized
	}
	fields := map[string]any{"action": "upload", "name": title, "parent": "", "folder": folder}
	switch format {
	case "folder":
		if len(payload) != 0 {
			return uploadResult{}, errInvalid
		}
		fields["action"] = "folder"
	case "pdf":
		if !wire.HasPDFMarkers(payload) {
			return uploadResult{}, invalidPDF
		}
		fields["format"] = format
	case "epub":
		if !wire.ValidEPUB(payload) {
			return uploadResult{}, errors.New("choose a valid EPUB of up to 64 MiB")
		}
		fields["format"] = format
	default:
		return uploadResult{}, errInvalid
	}
	head, err := m.store.latest(vault)
	if err != nil || head.Verify() != nil {
		return uploadResult{}, errors.New("no verified tablet snapshot is available")
	}
	fields["base"] = base64.StdEncoding.EncodeToString(head.Signature)
	proposal := randomID()
	if err := m.queueChange(ctx, vault, grant, proposal, fields, payload); err != nil {
		return uploadResult{}, err
	}
	if folder != "" {
		folder = "/" + folder
	}
	result := uploadResult{Status: "queued for tablet sync", Title: title, Folder: "My files" + folder}
	if grant.shared() {
		result.ChangeID = grant.changeID(vault, proposal, true)
		result.ExpectedID = wire.ProposalDocumentID(proposal)
	}
	return result, nil
}

func (m *mcpService) queueChange(ctx context.Context, vault string, grant mcpGrant, id string, fields map[string]any, payload []byte) error {
	fields["version"] = 1
	fields["created"] = time.Now().UnixMilli()
	header, err := json.Marshal(fields)
	if err != nil || len(header) > wire.MaxProposalHeader {
		return errors.New("the title and folder details are too long")
	}
	defer clear(header)

	preview, err := wire.SealMCPUpload(grant.Recipient, vault, id, true, header, nil)
	if err != nil {
		return errors.New("could not encrypt this change")
	}
	body, err := wire.SealMCPUpload(grant.Recipient, vault, id, false, header, payload)
	if err != nil {
		return errors.New("could not encrypt this change")
	}
	// Recheck after downloading, under the same lock as disconnect and deposit.
	current := func() error {
		active, err := m.loadGrant(vault)
		if ctx.Err() != nil || err != nil || grant.AccessHash != active.AccessHash || grant.SnapshotID != active.SnapshotID || !active.AccessUntil.After(time.Now()) {
			return errUnauthorized
		}
		return nil
	}
	err = m.store.deposit(vault, filepath.Join(m.store.vaultDir(vault), "proposals"), id, bytes.NewReader(body), preview, current)
	switch {
	case errors.Is(err, errMailboxLimit):
		return errors.New("the change queue is full, wait for the tablet to sync")
	case errors.Is(err, errUnauthorized):
		return errors.New("authorization expired before the change was queued")
	case err != nil:
		return errors.New("could not confirm this change, check the rmcsv library before retrying")
	}
	return nil
}

func downloadPDF(ctx context.Context, client *http.Client, file chatFile) ([]byte, error) {
	return downloadAttachment(ctx, client, file, "pdf")
}

func downloadAttachment(ctx context.Context, client *http.Client, file chatFile, format string) ([]byte, error) {
	expected, caption := "application/pdf", "PDF"
	if format == "epub" {
		expected, caption = "application/epub+zip", "EPUB"
	} else if format != "pdf" {
		return nil, errInvalid
	}
	invalid := errors.New("choose a complete " + caption + " of up to 64 MiB")
	if file.MIME != "" {
		kind, _, err := mime.ParseMediaType(file.MIME)
		if err != nil || (kind != expected && kind != "application/octet-stream") {
			return nil, invalid
		}
	}
	// File arguments are untrusted even when they conform to the tool schema.
	// Never forward relay credentials or expose a signed URL in an error.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, file.URL, nil)
	if err != nil || strings.TrimSpace(file.ID) == "" || req.URL.Scheme != "https" ||
		req.URL.User != nil || req.URL.Fragment != "" || !strings.HasSuffix(strings.ToLower(req.URL.Host), ".oaiusercontent.com") {
		return nil, errors.New("attach a " + caption + " from ChatGPT to send it to reMarkable")
	}
	unavailable := errors.New("could not download the " + caption + " from ChatGPT, reattach it and try again")
	res, err := client.Do(req)
	if err != nil {
		return nil, unavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, unavailable
	}
	if res.ContentLength > wire.MaxProposalFile {
		return nil, invalid
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, wire.MaxProposalFile+1))
	if err != nil {
		clear(data)
		return nil, unavailable
	}
	if len(data) > wire.MaxProposalFile {
		clear(data)
		return nil, invalid
	}
	return data, nil
}
