package relay

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// ReaderHandler allows the independently hosted client to read a vault and
// answer an invitation. Native tablet clients authenticate on their usual routes.
func (s *Store) ReaderHandler(origin string) (http.Handler, error) {
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" ||
			u.ForceQuery || u.Fragment != "" || strings.ContainsAny(origin, "*#%") ||
			origin != u.Scheme+"://"+u.Host || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))) {
			return nil, errors.New("RMCSV_READER_ORIGIN must be one exact HTTPS origin (HTTP is supported on localhost and numeric loopback)")
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Add("Vary", "Origin")
		origins := r.Header.Values("Origin")
		if len(origins) == 0 && r.Method != http.MethodOptions {
			s.ServeHTTP(w, r)
			return
		}
		if origin == "" || len(origins) != 1 || origins[0] != origin {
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
		w.Header().Set("Access-Control-Allow-Origin", origin)
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", method)
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		s.ServeHTTP(w, r)
	}), nil
}

func allowedPreflightHeaders(values []string) bool {
	for _, value := range values {
		for field := range strings.SplitSeq(value, ",") {
			switch strings.ToLower(strings.TrimSpace(field)) {
			case "authorization", "content-type":
			default:
				return false
			}
		}
	}
	return true
}

func browserRoute(method string, u *url.URL) bool {
	p := strings.Split(u.EscapedPath(), "/")
	if len(p) < 4 || p[0] != "" || p[1] != "v2" || !validHexID(p[3]) || u.RawQuery != "" || u.ForceQuery {
		return false
	}
	if p[2] == "accounts" {
		return len(p) == 4 && method == http.MethodGet
	}
	if p[2] != "vaults" {
		return false
	}

	switch {
	case len(p) == 5 && (p[4] == "head" || p[4] == "passphrase"):
		return method == http.MethodGet
	case len(p) == 6 && (p[4] == "objects" || p[4] == "readers"):
		return method == http.MethodGet && validHexID(p[5])
	case len(p) == 6 && p[4] == "revisions":
		n, err := strconv.ParseUint(p[5], 10, 64)
		return method == http.MethodGet && err == nil && n > 0 && p[5] == strconv.FormatUint(n, 10)
	case len(p) == 7 && p[4] == "links" && validHexID(p[5]):
		return (method == http.MethodPut && p[6] == "request") || (method == http.MethodGet && p[6] == "grant")
	}
	return false
}
