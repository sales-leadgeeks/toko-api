package security

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// TrustedProxies replaces RemoteAddr with the client's address when the request
// came through a trusted proxy. Each proxy appends the address it was called from
// to X-Forwarded-For, so the client is the last entry that is not itself a
// trusted proxy; what stands before it is the caller's own claim and is ignored.
func TrustedProxies(trusted []netip.Prefix) func(http.Handler) http.Handler {
	isTrusted := func(addr netip.Addr) bool {
		for _, prefix := range trusted {
			if prefix.Contains(addr) {
				return true
			}
		}
		return false
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			peer, ok := parseAddr(r.RemoteAddr)
			if !ok || !isTrusted(peer) {
				next.ServeHTTP(w, r)
				return
			}
			hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
			client := peer
			for i := len(hops) - 1; i >= 0 && isTrusted(client); i-- {
				hop, ok := parseAddr(hops[i])
				if !ok {
					break
				}
				client = hop
			}
			if client != peer {
				r = r.Clone(r.Context())
				r.RemoteAddr = net.JoinHostPort(client.String(), "0")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// parseAddr reads an address with or without a port.
func parseAddr(value string) (netip.Addr, bool) {
	value = strings.TrimSpace(value)
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	addr, err := netip.ParseAddr(strings.Trim(value, "[]"))
	return addr.Unmap().WithZone(""), err == nil
}
