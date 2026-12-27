package tenant

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

type contextKey string

const tenantContextKey contextKey = "tenant.id"

// Lookup finds the id of the store with a slug, or "" when there is none.
type Lookup func(ctx context.Context, slug string) (id string, err error)

// Resolver finds the store of a request: the id in the header, the store whose slug is
// the subdomain, or the default store.
type Resolver struct {
	HeaderName    string
	RootDomain    string
	DefaultTenant string
	// Lookup is asked for a subdomain. Without it, or when the subdomain is no store
	// (api.example.com), the default store answers.
	Lookup Lookup
	// Failed answers a request whose lookup failed.
	Failed func(w http.ResponseWriter, r *http.Request, err error)

	mu    sync.Mutex
	known map[string]found
}

type found struct {
	id    string
	until time.Time
}

const (
	lookupTTL = time.Minute
	maxKnown  = 1000 // a client can invent subdomains
)

// NewResolver returns a resolver for the header (X-Tenant-ID when empty), the domain
// the stores are below, and the id of the default store.
func NewResolver(headerName, rootDomain, defaultTenant string) *Resolver {
	if headerName == "" {
		headerName = "X-Tenant-ID"
	}
	return &Resolver{
		HeaderName:    headerName,
		RootDomain:    strings.ToLower(strings.TrimSpace(rootDomain)),
		DefaultTenant: strings.TrimSpace(defaultTenant),
	}
}

// Middleware resolves the tenant from the request and injects it into the context passed downstream.
func (r *Resolver) Middleware(next http.Handler) http.Handler {
	if r == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		id, err := r.Resolve(req)
		if err != nil {
			r.Failed(w, req, err)
			return
		}
		if id != "" {
			req = req.WithContext(WithTenant(req.Context(), id))
		}
		next.ServeHTTP(w, req)
	})
}

// Resolve returns the id of the request's store.
func (r *Resolver) Resolve(req *http.Request) (string, error) {
	if id := strings.TrimSpace(req.Header.Get(r.HeaderName)); id != "" {
		return id, nil
	}
	if slug := r.subdomainFromHost(hostWithoutPort(req.Host)); slug != "" && r.Lookup != nil {
		id, err := r.bySlug(req.Context(), slug)
		if err != nil || id != "" {
			return id, err
		}
	}
	return r.DefaultTenant, nil
}

func (r *Resolver) bySlug(ctx context.Context, slug string) (string, error) {
	now := time.Now()
	r.mu.Lock()
	hit, ok := r.known[slug]
	r.mu.Unlock()
	if ok && now.Before(hit.until) {
		return hit.id, nil
	}
	id, err := r.Lookup(ctx, slug)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.known == nil || len(r.known) >= maxKnown {
		r.known = map[string]found{}
	}
	r.known[slug] = found{id: id, until: now.Add(lookupTTL)}
	return id, nil
}

func (r *Resolver) subdomainFromHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return ""
	}

	if r.RootDomain != "" {
		if host == r.RootDomain {
			return ""
		}
		suffix := "." + r.RootDomain
		if strings.HasSuffix(host, suffix) {
			host = strings.TrimSuffix(host, suffix)
		} else {
			return ""
		}
	}

	parts := strings.Split(host, ".")
	if len(parts) == 0 {
		return ""
	}
	return parts[0]
}

func hostWithoutPort(hostport string) string {
	hostport = strings.TrimSpace(hostport)
	if hostport == "" {
		return ""
	}
	if strings.HasPrefix(hostport, "[") {
		if idx := strings.Index(hostport, "]"); idx != -1 {
			host := hostport[1:idx]
			if host != "" {
				return host
			}
		}
	}
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	if idx := strings.Index(hostport, ":"); idx != -1 && strings.Count(hostport, ":") == 1 {
		return hostport[:idx]
	}
	return hostport
}

// WithTenant stores the tenant identifier inside the context.
func WithTenant(ctx context.Context, tenantID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, tenantContextKey, tenantID)
}

// FromContext extracts the tenant identifier from the context if available.
func FromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	tenantID, ok := ctx.Value(tenantContextKey).(string)
	if !ok {
		return "", false
	}
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return "", false
	}
	return tenantID, true
}
