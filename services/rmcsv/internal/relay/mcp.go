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

// WithMCP mounts only the connector and its OAuth routes on the combined
// listener. An empty origin keeps the normal website and API unchanged.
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

func (m *mcpService) handler(next http.Handler) http.Handler {
	origin, _ := url.Parse(m.origin)
	server := mcp.NewServer(&mcp.Implementation{Name: "rmcsv", Version: "1.0.0"}, &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{}})
	mcp.AddTool(server, &mcp.Tool{
		Name: "upload_pdf", Title: "Send a PDF to reMarkable",
		Description: "Send one PDF (up to 64 MiB) to the user's reMarkable via rmcsv when explicitly requested. Each call creates a new copy. Ask which file if unclear. Success means queued. The tablet checks the folder on sync.",
		Meta:        mcp.Meta{"openai/fileParams": []string{"file"}, "securitySchemes": []any{map[string]any{"type": "oauth2", "scopes": []string{uploadScope}}}},
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(false), OpenWorldHint: new(false)},
	}, m.uploadPDF)
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 64 << 10,
		// The listener may be on loopback behind the TLS proxy. Check the exact
		// configured external Host for every request below.
		DisableLocalhostProtection: true,
	})
	protected := auth.RequireBearerToken(m.verifyToken, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: m.origin + "/.well-known/oauth-protected-resource/mcp", Scopes: []string{uploadScope},
	})(transport)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var serve http.HandlerFunc
		switch r.URL.EscapedPath() {
		case "/mcp":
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
	Status string `json:"status"`
	Title  string `json:"title"`
	Folder string `json:"folder"`
}

func (m *mcpService) uploadPDF(ctx context.Context, req *mcp.CallToolRequest, in uploadInput) (*mcp.CallToolResult, uploadResult, error) {
	if req.Extra == nil || req.Extra.TokenInfo == nil {
		return nil, uploadResult{}, errUnauthorized
	}
	info := req.Extra.TokenInfo
	grant, ok := info.Extra["grant"].(mcpGrant)
	if !ok {
		return nil, uploadResult{}, errUnauthorized
	}
	select {
	case m.uploads <- struct{}{}:
		defer func() { <-m.uploads }()
	default:
		return nil, uploadResult{}, errors.New("another upload is in progress, try again shortly")
	}
	ctx, cancel := context.WithTimeout(ctx, 110*time.Second)
	defer cancel()
	result, err := m.queuePDF(ctx, info.UserID, grant, in)
	return nil, result, err
}

var invalidPDF = errors.New("choose a complete PDF of up to 64 MiB")

func (m *mcpService) queuePDF(ctx context.Context, vault string, grant mcpGrant, in uploadInput) (uploadResult, error) {
	title := in.Title
	if title == "" {
		title = in.File.Name
		if title == "" {
			title = "Document"
		}
	}
	if len(title) >= 4 && strings.EqualFold(title[len(title)-4:], ".pdf") {
		title = title[:len(title)-4]
	}

	if !wire.ValidChangeTitle(title) {
		return uploadResult{}, errors.New("choose a title up to 512 UTF-8 bytes without slashes or control characters")
	}
	folder := "My files"
	if in.Folder != "" {
		if !wire.ValidMCPFolder(in.Folder) {
			return uploadResult{}, errors.New("choose an existing folder path relative to My files, up to 2048 UTF-8 bytes")
		}
		folder += "/" + in.Folder
	}
	pdf, err := downloadPDF(ctx, m.client, in.File)
	if err != nil {
		return uploadResult{}, err
	}
	defer clear(pdf)
	if !wire.HasPDFMarkers(pdf) {
		return uploadResult{}, invalidPDF
	}
	head, err := m.store.latest(vault)
	if err != nil || head.Verify() != nil {
		return uploadResult{}, errors.New("no verified tablet snapshot is available")
	}
	header, err := json.Marshal(map[string]any{
		"version": 1, "action": "upload", "format": "pdf", "parent": "", "folder": in.Folder, "name": title,
		"base": base64.StdEncoding.EncodeToString(head.Signature), "created": time.Now().UnixMilli(),
	})
	if err != nil || len(header) > wire.MaxProposalHeader {
		return uploadResult{}, errors.New("the title and folder details are too long")
	}
	defer clear(header)
	id := randomID()
	preview, err := wire.SealMCPUpload(grant.Recipient, vault, id, true, header, nil)
	if err != nil {
		return uploadResult{}, errors.New("could not encrypt this upload")
	}
	body, err := wire.SealMCPUpload(grant.Recipient, vault, id, false, header, pdf)
	if err != nil {
		return uploadResult{}, errors.New("could not encrypt this upload")
	}
	// Recheck after downloading, under the same lock as disconnect and deposit.
	current := func() error {
		active, err := m.loadGrant(vault)
		if ctx.Err() != nil || err != nil || grant.AccessHash != active.AccessHash || !active.AccessUntil.After(time.Now()) {
			return errUnauthorized
		}
		return nil
	}
	err = m.store.deposit(vault, filepath.Join(m.store.vaultDir(vault), "proposals"), id, bytes.NewReader(body), preview, current)
	switch {
	case errors.Is(err, errMailboxLimit):
		return uploadResult{}, errors.New("the change queue is full, wait for the tablet to sync")
	case errors.Is(err, errUnauthorized):
		return uploadResult{}, errors.New("authorization expired before the upload was queued")
	case err != nil:
		return uploadResult{}, errors.New("could not confirm this upload, check the rmcsv library before retrying")
	}
	return uploadResult{Status: "queued for tablet sync", Title: title, Folder: folder}, nil
}

func downloadPDF(ctx context.Context, client *http.Client, file chatFile) ([]byte, error) {
	if file.MIME != "" {
		kind, _, err := mime.ParseMediaType(file.MIME)
		if err != nil || (kind != "application/pdf" && kind != "application/octet-stream") {
			return nil, invalidPDF
		}
	}
	// File arguments are untrusted even when they conform to the tool schema.
	// Never forward relay credentials or expose a signed URL in an error.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, file.URL, nil)
	if err != nil || strings.TrimSpace(file.ID) == "" || req.URL.Scheme != "https" ||
		req.URL.User != nil || req.URL.Fragment != "" || !strings.HasSuffix(strings.ToLower(req.URL.Host), ".oaiusercontent.com") {
		return nil, errors.New("attach a PDF from ChatGPT to send it to reMarkable")
	}
	unavailable := errors.New("could not download the PDF from ChatGPT, reattach it and try again")
	res, err := client.Do(req)
	if err != nil {
		return nil, unavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, unavailable
	}
	if res.ContentLength > wire.MaxProposalFile {
		return nil, invalidPDF
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, wire.MaxProposalFile+1))
	if err != nil {
		clear(data)
		return nil, unavailable
	}
	if len(data) > wire.MaxProposalFile {
		clear(data)
		return nil, invalidPDF
	}
	return data, nil
}
