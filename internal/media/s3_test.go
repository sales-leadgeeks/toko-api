package media

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func newS3(endpoint string) *S3 {
	client := http.Client{}
	return &S3{
		Endpoint: endpoint, Region: "us-east-1", Bucket: "media", AccessKeyID: "key", SecretKey: "secret",
		PublicBaseURL: "https://cdn.example.test/", Do: func(_ context.Context, r *http.Request) (*http.Response, error) { return client.Do(r) },
	}
}

func TestS3Requests(t *testing.T) {
	answer, got := http.StatusOK, &http.Request{}
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(answer)
	}))
	defer server.Close()
	s, ctx := newS3(server.URL+"/"), context.Background()

	require.NoError(t, s.Put(ctx, "products/a/thumb.jpg", "image/jpeg", []byte("picture")))
	require.Equal(t, "PUT /media/products/a/thumb.jpg", got.Method+" "+got.URL.Path)
	require.Equal(t, "picture", string(body))
	sum := sha256.Sum256(body)
	require.Equal(t, hex.EncodeToString(sum[:]), got.Header.Get("X-Amz-Content-Sha256"))
	require.Equal(t, "image/jpeg", got.Header.Get("Content-Type"))
	require.Contains(t, got.Header.Get("Cache-Control"), "immutable")
	require.Regexp(t, `^AWS4-HMAC-SHA256 Credential=key/\d{8}/us-east-1/s3/aws4_request, SignedHeaders=.*host.*, Signature=[0-9a-f]{64}$`, got.Header.Get("Authorization"))
	require.Equal(t, "https://cdn.example.test/products/a/thumb.jpg", s.URL("products/a/thumb.jpg"))

	answer = http.StatusNotFound
	require.NoError(t, s.Delete(ctx, "gone.jpg"), "it is gone, as asked")
	require.Error(t, s.Put(ctx, "a.jpg", "image/jpeg", nil))
	answer = http.StatusForbidden
	require.ErrorContains(t, s.Delete(ctx, "a.jpg"), "403")
}

// TestS3Integration talks to a real S3 service. Set MEDIA_TEST_S3_ENDPOINT,
// MEDIA_TEST_S3_BUCKET, MEDIA_TEST_S3_KEY and MEDIA_TEST_S3_SECRET.
func TestS3Integration(t *testing.T) {
	endpoint := os.Getenv("MEDIA_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("MEDIA_TEST_S3_ENDPOINT not set; skipping the S3 test")
	}
	s, ctx := newS3(endpoint), context.Background()
	s.Bucket, s.AccessKeyID, s.SecretKey = os.Getenv("MEDIA_TEST_S3_BUCKET"), os.Getenv("MEDIA_TEST_S3_KEY"), os.Getenv("MEDIA_TEST_S3_SECRET")
	body := make([]byte, 300<<10)
	_, _ = rand.Read(body)
	require.NoError(t, s.Put(ctx, "products/it/large.jpg", "image/jpeg", body))
	require.NoError(t, s.Delete(ctx, "products/it/large.jpg"))
	require.NoError(t, s.Delete(ctx, "products/it/large.jpg"))
	s.SecretKey = "wrong"
	require.ErrorContains(t, s.Put(ctx, "products/it/large.jpg", "image/jpeg", body), "403")
}
