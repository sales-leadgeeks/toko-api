package shipping

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Only a destination that is not known is remembered as refused, not a wrong key.
func TestWhatTheCourierRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		http    int
		body    string
		refused bool
	}{
		"unknown destination":   {400, `{"rajaongkir":{"query":{"destination":"501"},"status":{"code":400,"description":"Bad request. Destination not found."}}}`, true},
		"the same with a 200":   {200, `{"rajaongkir":{"status":{"code":400,"description":"Bad request. Destination not found."}}}`, true},
		"too heavy":             {400, `{"rajaongkir":{"status":{"code":400,"description":"Bad request. Weight harus kurang dari 30000 gram."}}}`, true},
		"wrong key":             {400, `{"rajaongkir":{"query":{"destination":"501"},"status":{"code":400,"description":"Invalid key."}}}`, false},
		"not even JSON":         {400, `destination`, false},
		"an outage":             {503, `{"rajaongkir":{"status":{"code":503,"description":"destination"}}}`, false},
		"a very long complaint": {400, `{"rajaongkir":{"status":{"code":400,"description":"Destination ` + strings.Repeat("x", 9000) + `"}}}`, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.http)
			_, _ = io.WriteString(w, c.body)
		}))
		_, err := RajaOngkirClient{APIKey: "key", BaseURL: srv.URL}.Rates(context.Background(), RateReq{Origin: "1", Destination: "501", WeightGram: 1000, Courier: "jne"})
		srv.Close()
		require.Error(t, err, name)
		var refused *RefusedError
		require.Equal(t, c.refused, errors.As(err, &refused), name)
		require.Less(t, len(err.Error()), 400, name)
		_, again := ShopperMessage(err)
		require.Equal(t, !c.refused, again, name)
	}
}
