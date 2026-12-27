package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// AlertType is the notification type of a saved search with new products.
const AlertType = "saved_search.match"

const (
	// alertEvery is the shortest time between two notifications of one search.
	alertEvery = 24 * time.Hour
	// alertProducts is how many products a notification names.
	alertProducts = 5
	// maxAlertBatches bounds one run; the rest waits for the next one.
	maxAlertBatches = 50
)

// Alerts notifies customers of new products that match a saved search, at most
// once a day per search. Matches of a quiet day are collected for the next
// notification, so none is lost.
type Alerts struct {
	Pool *pgxpool.Pool
	Q    *dbgen.Queries
	// CheckEvery is the shortest time between two looks at one search.
	CheckEvery time.Duration
	BatchSize  int
	Logger     *zerolog.Logger
	Now        func() time.Time
}

// AlertCounts reports one run.
type AlertCounts struct {
	Checked, Notified, Failed int
}

// Run looks at every saved search that is due.
func (a *Alerts) Run(ctx context.Context) (AlertCounts, error) {
	var out AlertCounts
	now := time.Now()
	if a.Now != nil {
		now = a.Now()
	}
	batch := a.BatchSize
	if batch <= 0 {
		batch = 100
	}
	for range maxAlertBatches {
		ids, err := a.Q.ListSavedSearchesDueForAlert(ctx, dbgen.ListSavedSearchesDueForAlertParams{
			CheckedBefore: timestamp(now.Add(-a.CheckEvery)), NotifiedBefore: timestamp(now.Add(-alertEvery)), BatchSize: int32(batch),
		})
		if err != nil {
			return out, fmt.Errorf("list saved searches due: %w", err)
		}
		progress := 0
		for _, id := range ids {
			notified, err := a.check(ctx, id, now)
			if err != nil {
				if ctx.Err() != nil {
					return out, ctx.Err()
				}
				out.Failed++
				a.logger().Error().Err(err).Str("saved_search_id", id.String()).Msg("saved search alert failed")
				continue
			}
			progress++
			out.Checked++
			if notified {
				out.Notified++
			}
		}
		if len(ids) < batch || progress == 0 {
			break
		}
	}
	return out, nil
}

// check looks at one search and records the notification and the new position in
// one transaction, so a match is announced exactly once.
func (a *Alerts) check(ctx context.Context, id pgtype.UUID, now time.Time) (bool, error) {
	notified := false
	err := pgx.BeginFunc(ctx, a.Pool, func(tx pgx.Tx) error {
		q := a.Q.WithTx(tx)
		saved, err := q.LockSavedSearchForAlert(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // switched off, deleted, or another worker has it
		}
		if err != nil {
			return err
		}
		products, err := q.MatchNewProducts(ctx, matchParams(saved, now))
		if err != nil {
			return err
		}
		if len(products) > 0 {
			if err := notify(ctx, q, saved, products); err != nil {
				return err
			}
			notified = true
		}
		return q.MarkSavedSearchChecked(ctx, dbgen.MarkSavedSearchCheckedParams{ID: id, CheckedAt: timestamp(now), Notified: notified})
	})
	return notified, err
}

func matchParams(saved dbgen.SavedSearch, until time.Time) dbgen.MatchNewProductsParams {
	var f Filters
	_ = json.Unmarshal(saved.Filters, &f) // validated when it was saved
	params := dbgen.MatchNewProductsParams{
		TenantID: saved.TenantID, Since: saved.AlertCheckedAt, Until: timestamp(until),
		Q: pgtype.Text{String: f.Query, Valid: normaliseQuery(f.Query) != ""}, Categories: f.Categories, Brands: f.Brands,
		InStockOnly: f.InStockOnly, LimitValue: alertProducts,
	}
	if params.Categories == nil {
		params.Categories = []string{}
	}
	if params.Brands == nil {
		params.Brands = []string{}
	}
	low, high := f.prices()
	if low != nil {
		params.MinPrice = pgtype.Int8{Int64: *low, Valid: true}
	}
	if high != nil {
		params.MaxPrice = pgtype.Int8{Int64: *high, Valid: true}
	}
	return params
}

func notify(ctx context.Context, q *dbgen.Queries, saved dbgen.SavedSearch, products []dbgen.MatchNewProductsRow) error {
	total := products[0].Total
	items := make([]map[string]string, 0, len(products))
	for _, p := range products {
		items = append(items, map[string]string{"id": p.ID.String(), "slug": p.Slug, "title": p.Title})
	}
	data, err := json.Marshal(map[string]any{"savedSearchId": saved.ID.String(), "count": total, "products": items})
	if err != nil {
		return err
	}
	body := products[0].Title
	if total > 1 {
		body = fmt.Sprintf("%s dan %d produk lainnya", body, total-1)
	}
	_, err = q.CreateNotification(ctx, dbgen.CreateNotificationParams{
		UserID: saved.UserID, TenantID: saved.TenantID, Type: AlertType,
		Title: fmt.Sprintf("Produk baru untuk pencarian \"%s\"", saved.Name), Body: body, Data: data,
	})
	return err
}

// Prune deletes search activity that is older than it may be kept.
func (a *Alerts) Prune(ctx context.Context) (int64, error) {
	now := time.Now()
	if a.Now != nil {
		now = a.Now()
	}
	queries, err := a.Q.PruneSearchQueries(ctx, timestamp(now.Add(-popularWindow)))
	if err != nil {
		return 0, fmt.Errorf("prune search queries: %w", err)
	}
	history, err := a.Q.PruneSearchHistory(ctx, timestamp(now.Add(-historyWindow)))
	if err != nil {
		return queries, fmt.Errorf("prune search history: %w", err)
	}
	return queries + history, nil
}

func timestamp(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

func (a *Alerts) logger() *zerolog.Logger {
	if a.Logger != nil {
		return a.Logger
	}
	nop := zerolog.Nop()
	return &nop
}
