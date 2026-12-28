package app

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/config"
)

// Settings of the HTTP server's edge (OBS_*, SECURITY_*, RATE_LIMIT_*, HEALTH_*,
// AUDIT_*) are read where they are used. A value that cannot be read is the fallback.

func env(key, fallback string) string {
	if val := strings.TrimSpace(os.Getenv(key)); val != "" {
		return val
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	value := env(key, "")
	if value == "" {
		return fallback
	}
	on, known := config.Switch(value)
	if !known {
		WarnIgnored(key)
		return fallback
	}
	return on
}

// WarnIgnored logs settings whose value cannot be read, without the value.
func WarnIgnored(keys ...string) {
	for _, key := range keys {
		zerolog.Ctx(context.Background()).Warn().Str("setting", key).Msg("the value of this setting cannot be read and is ignored")
	}
}

func envFloat(key string, fallback float64) float64 {
	value := env(key, "")
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		WarnIgnored(key)
		return fallback
	}
	return parsed
}

func envInt(key string, fallback int) int {
	value := env(key, "")
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		WarnIgnored(key)
		return fallback
	}
	return parsed
}

// envPositive is envInt for a setting that 0 would switch off.
func envPositive(key string, fallback int) int {
	if n := envInt(key, fallback); n > 0 {
		return n
	}
	return fallback
}

func envMillis(key string, fallback int) time.Duration {
	return time.Duration(envInt(key, fallback)) * time.Millisecond
}

func envSameSite(key string, fallback http.SameSite) http.SameSite {
	switch strings.ToLower(env(key, "")) {
	case "strict":
		return http.SameSiteStrictMode
	case "none":
		return http.SameSiteNoneMode
	case "lax":
		return http.SameSiteLaxMode
	}
	return fallback
}
