package favorites

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/catalog"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

type Service struct {
	Q *dbgen.Queries
}

// Add marks a published product of the store as a favorite. Any other product is
// a 404.
func (s *Service) Add(ctx context.Context, userID, productID, tenantID pgtype.UUID) error {
	if _, err := catalog.PublishedProductID(ctx, s.Q, tenantID, productID.String()); err != nil {
		return err
	}
	return s.Q.AddFavorite(ctx, dbgen.AddFavoriteParams{
		UserID:    userID,
		ProductID: productID,
		TenantID:  tenantID,
	})
}

func (s *Service) Remove(ctx context.Context, userID, productID, tenantID pgtype.UUID) error {
	return s.Q.RemoveFavorite(ctx, dbgen.RemoveFavoriteParams{
		UserID:    userID,
		ProductID: productID,
		TenantID:  tenantID,
	})
}

// List never returns nil, so an empty list is [] in JSON.
func (s *Service) List(ctx context.Context, userID, tenantID pgtype.UUID) ([]dbgen.ListFavoritesRow, error) {
	rows, err := s.Q.ListFavorites(ctx, dbgen.ListFavoritesParams{
		UserID:   userID,
		TenantID: tenantID,
	})
	if rows == nil {
		rows = []dbgen.ListFavoritesRow{}
	}
	return rows, err
}

func (s *Service) Check(ctx context.Context, userID, productID, tenantID pgtype.UUID) (bool, error) {
	_, err := s.Q.CheckFavorite(ctx, dbgen.CheckFavoriteParams{
		UserID:    userID,
		ProductID: productID,
		TenantID:  tenantID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
