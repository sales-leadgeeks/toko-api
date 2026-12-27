package security

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
)

func TestTrustedProxies(t *testing.T) {
	loopback := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}
	edge := append([]netip.Prefix{netip.MustParsePrefix("173.245.48.0/20")}, loopback...)
	for name, tc := range map[string]struct {
		trusted   []netip.Prefix
		remote    string
		forwarded []string
		want      string
	}{
		"direct caller cannot name an address":   {loopback, "203.0.113.9:4000", []string{"198.51.100.1"}, "203.0.113.9"},
		"local proxy names the client":           {loopback, "127.0.0.1:4000", []string{"198.51.100.1"}, "198.51.100.1"},
		"IPv6 loopback":                          {loopback, "[::1]:4000", []string{"2001:db8::7"}, "2001:db8::7"},
		"IPv4 in IPv6":                           {loopback, "[::ffff:127.0.0.1]:4000", []string{"198.51.100.1"}, "198.51.100.1"},
		"the caller's own claim is ignored":      {loopback, "127.0.0.1:4000", []string{"10.0.0.1, 198.51.100.1"}, "198.51.100.1"},
		"the claim in a header of its own":       {loopback, "127.0.0.1:4000", []string{"10.0.0.1", "198.51.100.1"}, "198.51.100.1"},
		"an unlisted proxy counts as the client": {loopback, "127.0.0.1:4000", []string{"198.51.100.1, 173.245.48.7"}, "173.245.48.7"},
		"every listed proxy is skipped":          {edge, "127.0.0.1:4000", []string{"1.1.1.1, 198.51.100.1, 173.245.48.7"}, "198.51.100.1"},
		"no header":                              {loopback, "127.0.0.1:4000", nil, "127.0.0.1"},
		"nonsense":                               {loopback, "127.0.0.1:4000", []string{"198.51.100.1, unknown"}, "127.0.0.1"},
		"nonsense before the client is not read": {loopback, "127.0.0.1:4000", []string{"<script>, 198.51.100.1:55"}, "198.51.100.1"},
		"nobody trusted":                         {nil, "127.0.0.1:4000", []string{"198.51.100.1"}, "127.0.0.1"},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.remote
			for _, value := range tc.forwarded {
				req.Header.Add("X-Forwarded-For", value)
			}
			var got string
			TrustedProxies(tc.trusted)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got = common.ClientIP(r)
			})).ServeHTTP(httptest.NewRecorder(), req)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.remote, req.RemoteAddr, "the caller's request is not changed")
		})
	}
}
