package common

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// ClientIP returns the network peer address for the request.
//
// Forwarded headers are intentionally ignored. They are client-controlled
// unless a deployment has an explicitly configured, trusted proxy boundary;
// trusting them here would let callers spoof rate-limit and audit identities.
func ClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// CachePublic lets browsers and proxies keep an answer that is the same for everybody.
// It takes back the cookies set before: a proxy would hand them to other people.
func CachePublic(w http.ResponseWriter, maxAge time.Duration) {
	w.Header().Del("Set-Cookie")
	w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(maxAge.Seconds())))
}
