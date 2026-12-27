package notify

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
)

func TestHttpClientTargets(t *testing.T) {
	reached := false
	inside := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer inside.Close()

	_, err := HttpClient(time.Second, false, false).Get(inside.URL)
	require.ErrorIs(t, err, common.ErrUnsafeAddress)
	require.False(t, reached)

	redirect := httptest.NewServer(http.RedirectHandler(inside.URL, http.StatusFound))
	defer redirect.Close()
	resp, err := HttpClient(time.Second, false, true).Get(redirect.URL)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusFound, resp.StatusCode, "a redirect is an answer, not an instruction")
	require.False(t, reached)
}
