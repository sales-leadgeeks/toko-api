package catalog

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// PublishedProductID resolves a product reference (id or slug) to a published
// product of the store. Anything else is a 404 NOT_FOUND, whether the product is
// unknown, not published or belongs to another store.
func PublishedProductID(ctx context.Context, q interface {
	GetPublishedProductID(ctx context.Context, arg dbgen.GetPublishedProductIDParams) (pgtype.UUID, error)
}, tenantID pgtype.UUID, ref string) (pgtype.UUID, error) {
	id, _ := common.ParseUUID(ref)
	product, err := q.GetPublishedProductID(ctx, dbgen.GetPublishedProductIDParams{TenantID: tenantID, ID: id, Slug: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.UUID{}, common.ErrNotFound("product not found")
	}
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("resolve product: %w", err)
	}
	return product, nil
}
