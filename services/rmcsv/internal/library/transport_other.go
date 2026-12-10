//go:build !linux

package library

import "net/http"

func newRelayTransport() http.RoundTripper {
	return http.DefaultTransport
}
