package push

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

// ErrInvalidEndpoint is returned when a subscription endpoint is not an https
// URL of an allowed push service.
var ErrInvalidEndpoint = errors.New("push: invalid subscription endpoint")

// endpointError is an ErrInvalidEndpoint with the reason shown to the client.
type endpointError struct{ reason string }

func (e *endpointError) Error() string { return ErrInvalidEndpoint.Error() + ": " + e.reason }

func (e *endpointError) Unwrap() error { return ErrInvalidEndpoint }

// ValidateEndpoint checks a subscription endpoint before it is stored. The
// server later POSTs to this URL, so it must be an absolute https URL without
// credentials whose host is a DNS name (no IP literals) on the allowlist.
// Allowlist entries match exactly, or as a suffix when they start with ".".
// The single entry "*" disables the host allowlist but keeps the other rules.
func ValidateEndpoint(raw string, allowedHosts []string) error {
	u, err := parseHTTPS(raw)
	if err != nil {
		return err
	}
	if u.User != nil {
		return &endpointError{reason: "credentials are not allowed"}
	}
	host := strings.ToLower(u.Hostname())
	if _, err := netip.ParseAddr(host); err == nil {
		return &endpointError{reason: "IP address hosts are not allowed"}
	}
	if len(allowedHosts) == 1 && allowedHosts[0] == "*" {
		return nil
	}
	for _, allowed := range allowedHosts {
		allowed = strings.ToLower(strings.TrimSpace(allowed))
		if allowed == "" {
			continue
		}
		if strings.HasPrefix(allowed, ".") {
			if strings.HasSuffix(host, allowed) && len(host) > len(allowed) {
				return nil
			}
			continue
		}
		if host == allowed {
			return nil
		}
	}
	return &endpointError{reason: "host is not a known push service"}
}

// SendableEndpoint is the send-time check for stored rows (including rows
// stored before validation existed): the endpoint must be an absolute https URL.
func SendableEndpoint(raw string) error {
	_, err := parseHTTPS(raw)
	return err
}

func parseHTTPS(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, &endpointError{reason: "empty"}
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() {
		return nil, &endpointError{reason: "not an absolute URL"}
	}
	if u.Scheme != "https" {
		return nil, &endpointError{reason: "scheme must be https"}
	}
	if u.Hostname() == "" {
		return nil, &endpointError{reason: "missing host"}
	}
	return u, nil
}

// endpointHost returns the lower-cased host of an endpoint for logs and
// redacted errors. The path and query carry the subscription token and must
// never be logged.
func endpointHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return "invalid-endpoint"
	}
	return strings.ToLower(u.Hostname())
}
