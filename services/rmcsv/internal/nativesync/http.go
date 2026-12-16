// Package nativesync implements the stock tablet sync protocol on the local
// endpoint. Its plaintext HTTP handlers must never be mounted on the relay.
package nativesync

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"rmcsv/internal/library"
	"rmcsv/internal/wire"
)

var (
	ErrConflict = errors.New("root generation changed")
	ErrInvalid  = errors.New("invalid native sync request")
	ErrLimit    = errors.New("native sync limit exceeded")
	ErrNotReady = errors.New("tablet library not ready")
)

type Head struct {
	Generation int64  `json:"generation"`
	Hash       string `json:"hash"`
}

// Blob contains a native object at offset zero. SHA is its byte digest, which
// can differ from its address for a native manifest. The handler releases its backing storage after the response.
type Blob struct {
	File  *io.SectionReader
	Close func()
	CRC   string
	SHA   string
}

const MaxObjectSize = 1 << 30

type Backend interface {
	Head(context.Context) (Head, error)
	Commit(context.Context, string, int64) (Head, error)
	Open(context.Context, string) (Blob, error)
	Put(context.Context, string, io.Reader, int64, string) (string, error)
	// A nil argument requests the missing objects reachable from the committed head.
	Missing(context.Context, []string) ([]string, error)
}

type Service struct {
	backend       Backend
	authorize     func(*http.Request) bool
	account       string
	mux           *http.ServeMux
	mu            sync.Mutex
	changed       chan struct{}
	screenSockets map[chan []byte]string
	recheck       chan struct{}
}

func New(backend Backend, authorize func(*http.Request) bool, account string) *Service {
	s := &Service{backend: backend, authorize: authorize, account: account, mux: http.NewServeMux(), changed: make(chan struct{}), recheck: make(chan struct{}, 1)}
	s.mux.HandleFunc("GET /sync/v3/root", s.getRoot)
	s.mux.HandleFunc("GET /sync/v4/root", s.getRoot)
	s.mux.HandleFunc("PUT /sync/v3/root", s.putRoot)
	s.mux.HandleFunc("GET /sync/v3/files/{hash}", s.file)
	s.mux.HandleFunc("PUT /sync/v3/files/{hash}", s.file)
	s.mux.HandleFunc("POST /sync/v3/check-files", s.missing)
	s.mux.HandleFunc("GET /sync/v3/missing", s.missing)
	s.mux.HandleFunc("POST /sync/v2/sync-complete", s.complete)
	s.mux.HandleFunc("POST /api/v1/sync-complete", s.complete)
	s.mux.HandleFunc("GET /notifications/ws/json/1", s.notifications)
	s.mux.HandleFunc("POST /sync/reports/v1", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	return s
}

// The stock room API uses the same loopback and bearer checks as document sync.
func (s *Service) HandleScreen(h http.Handler) { s.mux.Handle("/screenshare/v1/", h) }

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		http.Error(w, "local connection required", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.Path == "/liveness" {
		w.WriteHeader(http.StatusOK)
		return
	}
	if s.authorize == nil || !s.authorize(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s.mux.ServeHTTP(w, r)
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

func CRCText(sum uint32) string {
	var raw [4]byte
	binary.BigEndian.PutUint32(raw[:], sum)
	return "crc32c=" + base64.StdEncoding.EncodeToString(raw[:])
}

// X-Goog-Hash may contain other comma-separated digest algorithms.
func CheckCRC(claimed, actual string) error {
	for part := range strings.SplitSeq(claimed, ",") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "crc32c=") && part != actual {
			return ErrInvalid
		}
	}
	return nil
}

func failure(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, os.ErrNotExist):
		status = http.StatusNotFound
	case errors.Is(err, ErrLimit), errors.As(err, &tooLarge):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, ErrConflict):
		status = http.StatusPreconditionFailed
	case errors.Is(err, ErrNotReady):
		status = http.StatusServiceUnavailable
		if w.Header().Get("Retry-After") == "" {
			w.Header().Set("Retry-After", "5")
		}
	}
	http.Error(w, http.StatusText(status), status)
}

func (s *Service) backendFailure(w http.ResponseWriter, err error) {
	if library.RelayUnavailable(err) {
		if hold := time.Until(library.RelayRetryAt(err)); hold > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int((hold+time.Second-1)/time.Second)))
		}
		s.requestRecheck()
		failure(w, ErrNotReady)
		return
	}
	failure(w, err)
}

func readJSON(w http.ResponseWriter, r *http.Request, limit int64, out any) error {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return err
	}
	if json.Unmarshal(data, out) != nil {
		return ErrInvalid
	}
	return nil
}

func writeJSON(w http.ResponseWriter, value any, checksum bool) {
	data, err := json.Marshal(value)
	if err != nil {
		failure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if checksum {
		w.Header().Set("x-goog-hash", CRCText(crc32.Checksum(data, castagnoli)))
	}
	w.Write(data)
}

func (s *Service) getRoot(w http.ResponseWriter, r *http.Request) {
	root, err := s.backend.Head(r.Context())
	if err == nil && (!wire.ValidID(root.Hash) || root.Generation < 1) {
		// A synthetic empty root could tell the tablet to erase its library.
		err = ErrNotReady
	}
	if err != nil {
		s.backendFailure(w, err)
		return
	}
	if r.URL.Path == "/sync/v4/root" {
		writeJSON(w, struct {
			Head
			SchemaVersion int `json:"schemaVersion"`
		}{root, 3}, true)
		return
	}
	writeJSON(w, root, false)
}

func (s *Service) putRoot(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Generation *int64
		Hash       string
	}
	if err := readJSON(w, r, 4096, &in); err != nil {
		failure(w, err)
		return
	}
	if in.Generation == nil || *in.Generation < 0 || !wire.ValidID(in.Hash) {
		failure(w, ErrInvalid)
		return
	}
	root, err := s.backend.Commit(r.Context(), in.Hash, *in.Generation)
	if err != nil {
		s.backendFailure(w, err)
		return
	}
	writeJSON(w, root, false)
}

func (s *Service) file(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("hash")
	if !wire.ValidID(id) {
		failure(w, ErrInvalid)
		return
	}
	if r.Method == http.MethodPut {
		if r.ContentLength > MaxObjectSize {
			failure(w, ErrLimit)
			return
		}
		body := http.MaxBytesReader(w, r.Body, MaxObjectSize)
		crc, err := s.backend.Put(r.Context(), id, body, r.ContentLength, strings.Join(r.Header.Values("x-goog-hash"), ","))
		if err != nil {
			s.backendFailure(w, err)
			return
		}
		w.Header().Set("x-goog-hash", crc)
		w.WriteHeader(http.StatusOK)
		return
	}
	obj, err := s.backend.Open(r.Context(), id)
	if err != nil {
		s.backendFailure(w, err)
		return
	}
	defer obj.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("x-goog-hash", obj.CRC)
	w.Header().Set("x-goog-generation", "1")
	w.Header().Set("ETag", strconv.Quote(obj.SHA))
	http.ServeContent(w, r, "", time.Time{}, obj.File)
}

func (s *Service) missing(w http.ResponseWriter, r *http.Request) {
	var files []string
	field := "hashes"
	if r.Method == http.MethodPost {
		var in struct{ Files []string }
		if err := readJSON(w, r, 2<<20, &in); err != nil {
			failure(w, err)
			return
		}
		if in.Files == nil {
			failure(w, ErrInvalid)
			return
		}
		if len(in.Files) > 20000 {
			failure(w, ErrLimit)
			return
		}
		for _, id := range in.Files {
			if !wire.ValidID(id) {
				failure(w, ErrInvalid)
				return
			}
		}
		files, field = in.Files, "missingFiles"
	}
	missing, err := s.backend.Missing(r.Context(), files)
	if err != nil {
		s.backendFailure(w, err)
		return
	}
	if missing == nil {
		missing = []string{}
	}
	writeJSON(w, map[string][]string{field: missing}, false)
}

func (s *Service) complete(w http.ResponseWriter, r *http.Request) {
	root, err := s.backend.Head(r.Context())
	if err != nil {
		s.backendFailure(w, err)
		return
	}
	writeJSON(w, map[string]any{"id": messageID(), "generation": root.Generation}, false)
}
