package relay

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"rmcsv/internal/wire"
)

// ReaderHandler admits the bundled reader and optionally one separately hosted reader.
// Native clients present their bearer credentials without browser request headers.
func (s *Store) ReaderHandler(origin string) (http.Handler, error) {
	if origin != "" && !validReaderOrigin(origin) {
		return nil, errors.New("RMCSV_READER_ORIGIN must be one exact HTTPS origin (HTTP is supported on localhost and numeric loopback)")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Add("Vary", "Origin")
		w.Header().Add("Vary", "Sec-Fetch-Site")
		origins := r.Header.Values("Origin")
		sites := r.Header.Values("Sec-Fetch-Site")
		if len(origins) == 0 && len(sites) == 0 && r.Method != http.MethodOptions {
			s.ServeHTTP(w, r)
			return
		}
		if len(origins) > 1 || len(sites) > 1 || (len(origins) == 1 && !validReaderOrigin(origins[0])) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		external := len(origins) == 1 && origins[0] == origin
		// This header is set by the browser and remains accurate when a proxy terminates TLS.
		// Without Fetch Metadata, use only the origin of the direct connection.
		same := len(sites) == 1 && sites[0] == "same-origin"
		if len(sites) == 0 && len(origins) == 1 {
			scheme := "http"
			if r.TLS != nil {
				scheme = "https"
			}
			same = origins[0] == scheme+"://"+r.Host
		}
		if !same && !external {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		method := r.Method
		if r.Method == http.MethodOptions {
			w.Header().Add("Vary", "Access-Control-Request-Method")
			w.Header().Add("Vary", "Access-Control-Request-Headers")
			methods := r.Header.Values("Access-Control-Request-Method")
			if len(methods) != 1 || !allowedPreflightHeaders(r.Header.Values("Access-Control-Request-Headers")) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			method = methods[0]
		}
		if !browserRoute(method, r.URL) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if external {
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", method)
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Rmcsv-Change-Preview")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		s.ServeHTTP(w, r)
	}), nil
}

func validReaderOrigin(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Hostname() != "" && u.User == nil && origin == u.Scheme+"://"+u.Host &&
		!strings.ContainsAny(origin, `*#%,;'"\`) &&
		(u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())))
}

func allowedPreflightHeaders(values []string) bool {
	for _, value := range values {
		for field := range strings.SplitSeq(value, ",") {
			switch strings.ToLower(strings.TrimSpace(field)) {
			case "authorization", "content-type", "x-rmcsv-change-preview":
			default:
				return false
			}
		}
	}
	return true
}

func browserRoute(method string, u *url.URL) bool {
	p := strings.Split(u.EscapedPath(), "/")
	if len(p) < 4 || p[0] != "" || p[1] != "v2" || !wire.ValidID(p[3]) || u.RawQuery != "" || u.ForceQuery {
		return false
	}
	if p[2] == "accounts" {
		return len(p) == 4 && method == http.MethodGet
	}
	if p[2] != "vaults" {
		return false
	}

	switch {
	case len(p) >= 5 && p[4] == "screen":
		if len(p) == 7 && p[5] == "live" && wire.ValidID(p[6]) {
			return method == http.MethodGet || method == http.MethodPost
		}
		return method == http.MethodGet && (len(p) == 5 || len(p) == 6 && p[5] != "receivers" && p[5] != "ice")
	case len(p) == 5 && (p[4] == "head" || p[4] == "passphrase"):
		return method == http.MethodGet
	case len(p) == 6 && p[4] == "object-batch":
		return method == http.MethodGet && batchObjectIDs(p[5]) != nil
	case len(p) == 6 && (p[4] == "objects" || p[4] == "readers"):
		return method == http.MethodGet && wire.ValidID(p[5])
	case len(p) == 6 && p[4] == "proposals":
		return (method == http.MethodGet && p[5] == "index") || (wire.ValidID(p[5]) && (method == http.MethodPut || method == http.MethodGet || method == http.MethodDelete))
	case len(p) == 6 && p[4] == "revisions":
		if _, _, ok := revisionRange(p[5]); ok {
			return method == http.MethodGet
		}
		n, err := strconv.ParseUint(p[5], 10, 64)
		return method == http.MethodGet && err == nil && n > 0 && p[5] == strconv.FormatUint(n, 10)
	case len(p) == 7 && p[4] == "links" && wire.ValidID(p[5]):
		return (method == http.MethodPut && p[6] == "request") || (method == http.MethodGet && p[6] == "grant")
	}
	return false
}
