package rbac

import (
	"net/http"
	"slices"
	"strings"
)

// RequireAny guards h with at least one of perms, for routes outside /admin that
// several staff roles share. Mount it after RequireAuth and RequireMembership,
// which put the caller's role on the context. It panics on an empty list so a
// misconfigured route fails at startup.
func RequireAny(h http.HandlerFunc, perms ...Permission) http.HandlerFunc {
	if len(perms) == 0 || slices.Contains(perms, "") {
		panic("rbac: RequireAny called without permissions")
	}
	names := make([]string, len(perms))
	for i, p := range perms {
		names[i] = string(p)
	}
	required := strings.Join(names, " or ")
	return func(w http.ResponseWriter, r *http.Request) {
		role, ok := RoleFromContext(r.Context())
		if ok && slices.ContainsFunc(perms, role.Has) {
			h(w, r)
			return
		}
		forbidden(w, "insufficient permissions", required)
	}
}
