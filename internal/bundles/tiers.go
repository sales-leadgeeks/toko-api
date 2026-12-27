package bundles

import (
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// Tier is the unit price of a product from MinQty pieces in one cart line.
type Tier struct {
	MinQty    int32 `json:"minQty"`
	UnitPrice int64 `json:"unitPrice"`
}

// Tiers handles GET /admin/products/{id}/price-tiers.
func (h *Handler) Tiers(w http.ResponseWriter, r *http.Request) {
	tenant, id, err := target(r)
	if err == nil {
		_, err = h.Q.GetProductForCart(r.Context(), dbgen.GetProductForCartParams{ID: id, TenantID: tenant})
		if errors.Is(err, pgx.ErrNoRows) {
			err = common.ErrNotFound("product not found")
		}
	}
	tiers := []Tier{}
	if err == nil {
		var rows []dbgen.ListPriceTiersRow
		rows, err = h.Q.ListPriceTiers(r.Context(), dbgen.ListPriceTiersParams{ProductID: id, TenantID: tenant})
		for _, row := range rows {
			tiers = append(tiers, Tier(row))
		}
	}
	answer(w, r, http.StatusOK, map[string]any{"tiers": tiers}, err, "load price tiers")
}

// SetTiers handles PUT /admin/products/{id}/price-tiers. It replaces all tiers; an
// empty list removes them.
func (h *Handler) SetTiers(w http.ResponseWriter, r *http.Request) {
	tenant, id, err := target(r)
	var in struct {
		Tiers *[]Tier `json:"tiers"`
	}
	if err == nil {
		err = common.DecodeJSON(r, &in)
	}
	if err == nil && in.Tiers == nil {
		err = common.ErrValidation("tiers", "tiers are required")
	}
	if err != nil {
		common.WriteError(w, r, err, "save price tiers")
		return
	}
	tiers := slices.Clone(*in.Tiers)
	slices.SortFunc(tiers, func(a, b Tier) int { return int(a.MinQty) - int(b.MinQty) })
	err = h.inTx(r.Context(), func(q *dbgen.Queries) error {
		product, err := q.LockProductForTiers(r.Context(), dbgen.LockProductForTiersParams{ID: id, TenantID: tenant})
		if errors.Is(err, pgx.ErrNoRows) {
			return common.ErrNotFound("product not found")
		}
		if err != nil {
			return err
		}
		if err := checkTiers(tiers, product.Price); err != nil {
			return err
		}
		if err := q.DeletePriceTiers(r.Context(), dbgen.DeletePriceTiersParams{ProductID: id, TenantID: tenant}); err != nil {
			return err
		}
		for _, tier := range tiers {
			if err := q.CreatePriceTier(r.Context(), dbgen.CreatePriceTierParams{ProductID: id, TenantID: tenant, MinQty: tier.MinQty, UnitPrice: tier.UnitPrice}); err != nil {
				return err
			}
		}
		return nil
	})
	if tiers == nil {
		tiers = []Tier{}
	}
	answer(w, r, http.StatusOK, map[string]any{"tiers": tiers}, err, "save price tiers")
}

// checkTiers wants a lower price for every larger quantity.
func checkTiers(tiers []Tier, price int64) error {
	if len(tiers) > maxTiers {
		return common.ErrValidation("tiers", "a product has at most 10 tiers")
	}
	below, qty := price, int32(1)
	for _, tier := range tiers {
		switch {
		case tier.MinQty <= qty || tier.MinQty > maxTierQty:
			return common.ErrValidation("tiers", "minQty must be between 2 and 10000 and different in every tier")
		case tier.UnitPrice <= 0 || tier.UnitPrice >= below:
			return common.ErrValidation("tiers", "unitPrice must be lower than the price for a smaller quantity")
		}
		below, qty = tier.UnitPrice, tier.MinQty
	}
	return nil
}
