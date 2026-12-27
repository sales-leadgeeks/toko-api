package app

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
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
	switch strings.ToLower(env(key, "")) {
	case "1", "t", "true", "yes", "on":
		return true
	case "0", "f", "false", "no", "off":
		return false
	}
	return fallback
}

func envFloat(key string, fallback float64) float64 {
	if parsed, err := strconv.ParseFloat(env(key, ""), 64); err == nil {
		return parsed
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if parsed, err := strconv.Atoi(env(key, "")); err == nil {
		return parsed
	}
	return fallback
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
