package media

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/config"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/resilience"
)

// New builds the service from the settings. It returns nil while
// MEDIA_STORAGE_ENABLED is off.
func New(cfg *config.Config, pool *pgxpool.Pool, q *dbgen.Queries) *Service {
	if !cfg.MediaStorageEnabled {
		return nil
	}
	client := &resilience.HTTPClient{
		Client:      &http.Client{Timeout: 30 * time.Second},
		Breaker:     resilience.NewBreaker(10, 0.5, 30*time.Second),
		MaxAttempts: 3,
		BaseBackoff: cfg.RetryBase,
		Jitter:      cfg.RetryJitterPercent,
		Timeout:     30 * time.Second,
		Target:      "media-storage",
	}
	return &Service{Pool: pool, Q: q, Storage: &S3{
		Endpoint: cfg.MediaS3Endpoint, Region: cfg.MediaS3Region, Bucket: cfg.MediaS3Bucket,
		AccessKeyID: cfg.MediaS3AccessKeyID, SecretKey: cfg.MediaS3SecretKey,
		PublicBaseURL: cfg.MediaPublicBaseURL, Do: client.Do,
	}}
}
