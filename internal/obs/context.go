package obs

import (
	"context"

	"github.com/go-chi/chi/v5"
)

// RoutePatternFromContext is the pattern of the route that chi found for a request, such
// as /api/v1/orders/{orderId}. It is known only after the handler ran, and "" before.
func RoutePatternFromContext(ctx context.Context) string {
	if rc := chi.RouteContext(ctx); rc != nil {
		return rc.RoutePattern()
	}
	return ""
}
