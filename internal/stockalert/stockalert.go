// Package stockalert tells staff when the stock of a variant gets low.
package stockalert

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/catalog"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/rbac"
)

const (
	// Type is the notification type.
	Type = "inventory.low_stock"
	// maxSingle is how many variants of one run get a notification each. More,
	// for example when a store has just switched the alerts on, share one.
	maxSingle = 10
)

// Alerts looks for low stock in the stores that want to know.
type Alerts struct {
	Pool *pgxpool.Pool
	Q    *dbgen.Queries
}

// Counts summarises a run.
type Counts struct{ Stores, Variants, Notifications int }

// Run looks at every store once. A store that fails does not stop the others.
func (a *Alerts) Run(ctx context.Context) (Counts, error) {
	var out Counts
	stores, err := a.Q.ListStoresWithLowStockAlerts(ctx)
	if err != nil {
		return out, fmt.Errorf("list stores with low-stock alerts: %w", err)
	}
	var failed error
	for _, store := range stores {
		variants, notifications, err := a.store(ctx, store.ID, catalog.ParseLowStockThreshold(store.Settings))
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("low stock of store %s: %w", store.ID.String(), err))
			continue
		}
		out.Stores++
		out.Variants += variants
		out.Notifications += notifications
	}
	return out, failed
}

func (a *Alerts) store(ctx context.Context, tenantID pgtype.UUID, threshold int32) (variants, notifications int, err error) {
	err = pgx.BeginFunc(ctx, a.Pool, func(tx pgx.Tx) error {
		q := a.Q.WithTx(tx)
		if _, err := q.ForgetRestockedVariants(ctx, dbgen.ForgetRestockedVariantsParams{TenantID: tenantID, DefaultThreshold: threshold}); err != nil {
			return err
		}
		low, err := q.ClaimLowStockVariants(ctx, dbgen.ClaimLowStockVariantsParams{TenantID: tenantID, DefaultThreshold: threshold})
		if err != nil {
			return err
		}
		variants = len(low)
		for _, message := range messages(low) {
			data, err := json.Marshal(message.data)
			if err != nil {
				return err
			}
			sent, err := q.NotifyStaff(ctx, dbgen.NotifyStaffParams{
				Type: Type, Title: message.title, Body: message.body, Data: data, TenantID: tenantID, Roles: recipients(),
			})
			if err != nil {
				return err
			}
			notifications += int(sent)
		}
		return nil
	})
	return variants, notifications, err
}

type message struct {
	title, body string
	data        map[string]any
}

func messages(low []dbgen.ClaimLowStockVariantsRow) []message {
	if len(low) > maxSingle {
		return []message{{
			title: "Stok menipis",
			body:  fmt.Sprintf("%d varian produk mencapai batas stok minimum.", len(low)),
			data:  map[string]any{"count": len(low)},
		}}
	}
	out := make([]message, 0, len(low))
	for _, v := range low {
		title, body := "Stok menipis", fmt.Sprintf("%s: sisa %d.", v.Title, v.Stock)
		if v.Stock <= 0 {
			title, body = "Stok habis", v.Title+": stok habis."
		}
		out = append(out, message{title, body, map[string]any{
			"productId": v.ProductID.String(), "variantId": v.VariantID.String(), "sku": v.Sku.String,
			"stock": v.Stock, "threshold": v.Threshold,
		}})
	}
	return out
}

// recipients are the roles, as stored, that may see the inventory.
func recipients() []string {
	var roles []string
	for _, role := range rbac.AllRoles() {
		if role.Has(rbac.PermInventoryRead) {
			roles = append(roles, role.DB())
		}
	}
	return roles
}
