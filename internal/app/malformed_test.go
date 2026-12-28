package app

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestMalformedRequests sends every route a body that is not JSON, JSON of the wrong
// type, and ids that are none. The answer is a documented mistake of the client.
// POST /carts is left out: it takes anything it cannot read as an empty body.
func TestMalformedRequests(t *testing.T) {
	m := newMatrix(newContract(t))
	seen := map[string]bool{}
	for _, r := range accessRoutes() {
		if seen[r.op] || r.unchecked || r.op == "POST /api/v1/carts" {
			continue
		}
		seen[r.op] = true
		sender := m.customer
		if r.access == staff {
			sender = m.platform
		}
		t.Run(r.op, func(t *testing.T) {
			s := m.in(t, m.tenant)
			send := func(what string, path []string, raw []byte) response {
				res := s.call(request{op: r.op, path: path, raw: raw, contentType: "application/json", as: sender})
				assert.Less(t, res.status, 500, "%s: %s", what, res.raw)
				return res
			}
			path := make([]string, len(r.path))
			for i := range path {
				path[i] = unknownID
			}
			if r.body != nil {
				for _, raw := range []string{`{`, `"text"`} {
					res := send("body "+raw, path, []byte(raw))
					if res.status < 400 {
						t.Errorf("body %s is accepted: %d %s", raw, res.status, res.raw)
					}
				}
			}
			for i := range path {
				path[i] = "x"
			}
			if len(path) > 0 && !strings.HasPrefix(r.op, http.MethodPost) {
				send("path x", path, nil)
			} else if len(path) > 0 {
				send("path x", path, []byte(`{}`))
			}
		})
	}
}
