package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// Storage keeps public files.
type Storage interface {
	Put(ctx context.Context, key, contentType string, body []byte) error
	// Delete succeeds when there is no such file.
	Delete(ctx context.Context, key string) error
	// URL is where browsers load the file.
	URL(key string) string
}

// S3 is a bucket of any S3-compatible service (AWS, Cloudflare R2, MinIO).
type S3 struct {
	Endpoint      string // https://<account>.r2.cloudflarestorage.com
	Region        string // "auto" for R2
	Bucket        string
	AccessKeyID   string
	SecretKey     string
	PublicBaseURL string // https://cdn.example.com
	Do            func(context.Context, *http.Request) (*http.Response, error)
}

// Put implements Storage. File names are never used again, so browsers and CDNs
// may keep them for good.
func (s *S3) Put(ctx context.Context, key, contentType string, body []byte) error {
	return s.send(ctx, http.MethodPut, key, body, http.Header{
		"Content-Type": {contentType}, "Cache-Control": {"public, max-age=31536000, immutable"},
	})
}

// Delete implements Storage.
func (s *S3) Delete(ctx context.Context, key string) error {
	return s.send(ctx, http.MethodDelete, key, nil, http.Header{})
}

// URL implements Storage.
func (s *S3) URL(key string) string { return strings.TrimRight(s.PublicBaseURL, "/") + "/" + key }

func (s *S3) send(ctx context.Context, method, key string, body []byte, header http.Header) error {
	target := strings.TrimRight(s.Endpoint, "/") + "/" + url.PathEscape(s.Bucket) + "/" + key
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("media storage: %w", err)
	}
	req.Header = header
	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:])
	req.Header.Set("X-Amz-Content-Sha256", hash)
	signer := v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true }) // as S3 does it
	credentials := aws.Credentials{AccessKeyID: s.AccessKeyID, SecretAccessKey: s.SecretKey}
	if err := signer.SignHTTP(ctx, credentials, req, hash, "s3", s.Region, time.Now()); err != nil {
		return fmt.Errorf("media storage: sign: %w", err)
	}
	resp, err := s.Do(ctx, req)
	if err != nil {
		return fmt.Errorf("media storage: %s: %w", method, err)
	}
	defer resp.Body.Close() //nolint:errcheck // the answer was read
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode/100 == 2 || (method == http.MethodDelete && resp.StatusCode == http.StatusNotFound) {
		return nil
	}
	return errors.New("media storage: " + method + " answered " + resp.Status + ": " + string(answer))
}
