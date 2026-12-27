package recommendations

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

const (
	// orderWindow is how long an order counts for what is bought together.
	orderWindow = 180 * 24 * time.Hour
	// maxOrderItems leaves out orders with more lines.
	maxOrderItems = 50
	// viewWindow is how long a view counts for what visitors look at.
	viewWindow = GuestViewRetention
	// minPairVisitors keeps a pair private until several visitors looked at both.
	minPairVisitors = 2
	// maxGuestViews is how many guest views a store keeps.
	maxGuestViews = 500_000
	// pairBatch is how many products one transaction works on.
	pairBatch = 500
)

// Pairs keeps order_product_pairs and product_view_pairs, the products bought and
// looked at together. It is their only writer.
type Pairs struct {
	Pool *pgxpool.Pool
	Q    *dbgen.Queries
}

// PairCounts summarises a run.
type PairCounts struct {
	Stores  int
	Saved   int
	Deleted int
	// Deferred batches met a change made at the same time and wait for the next run.
	Deferred int
	// SurplusViews are guest views deleted beyond what a store keeps.
	SurplusViews int
}

var errStoreBusy = errors.New("another run works on the store")

// Rebuild counts the pairs of every store again. The pairs are computed from the
// orders and views as they are, so running it again changes nothing, and a pair
// without recent orders or views disappears.
func (p *Pairs) Rebuild(ctx context.Context) (PairCounts, error) {
	var counts PairCounts
	stores, err := p.Q.ListTenantIDsForProductSales(ctx)
	if err != nil {
		return counts, fmt.Errorf("list stores: %w", err)
	}
	// A run that is out of time leaves other stores behind each time.
	rand.Shuffle(len(stores), func(i, j int) { stores[i], stores[j] = stores[j], stores[i] })
	var failed error
	for _, store := range stores {
		if err := ctx.Err(); err != nil {
			return counts, errors.Join(failed, err)
		}
		switch err := p.rebuildStore(ctx, store, &counts); {
		case errors.Is(err, errStoreBusy):
		case err != nil:
			failed = errors.Join(failed, fmt.Errorf("pairs of store %s: %w", store.String(), err))
		default:
			counts.Stores++
		}
	}
	return counts, failed
}

func (p *Pairs) rebuildStore(ctx context.Context, tenantID pgtype.UUID, counts *PairCounts) error {
	surplus, err := p.Q.DeleteSurplusGuestViews(ctx, dbgen.DeleteSurplusGuestViewsParams{TenantID: tenantID, Keep: maxGuestViews})
	if err != nil {
		return fmt.Errorf("delete surplus guest views: %w", err)
	}
	counts.SurplusViews += int(surplus)

	after := pgtype.UUID{Valid: true} // the smallest id
	for {
		products, err := p.Q.ListProductIDsAfter(ctx, dbgen.ListProductIDsAfterParams{TenantID: tenantID, After: after, LimitValue: pairBatch})
		if err != nil {
			return fmt.Errorf("list products: %w", err)
		}
		if len(products) == 0 {
			return nil
		}
		saved, deleted, err := p.rebuildBatch(ctx, tenantID, products)
		switch pgCode(err) {
		case codeForeignKey, codeLockTimeout, codeDeadlock:
			counts.Deferred++
		default:
			if err != nil {
				return err
			}
		}
		counts.Saved += saved
		counts.Deleted += deleted
		after = products[len(products)-1]
	}
}

// rebuildBatch works on the pairs whose first product is one of products, in a
// short transaction: a new pair locks its products against deletion.
func (p *Pairs) rebuildBatch(ctx context.Context, tenantID pgtype.UUID, products []pgtype.UUID) (saved, deleted int, err error) {
	now := time.Now()
	since := func(window time.Duration) pgtype.Timestamptz {
		return pgtype.Timestamptz{Time: now.Add(-window), Valid: true}
	}
	err = pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		// Give way to staff who delete a product. It is shorter than deadlock_timeout,
		// so it is never their request that is cancelled.
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '500ms'`); err != nil {
			return err
		}
		q := p.Q.WithTx(tx)
		locked, err := q.TryLockRecommendationPairs(ctx, tenantID)
		if err != nil {
			return err
		}
		if !locked {
			return errStoreBusy
		}
		orders, err := q.RebuildOrderPairs(ctx, dbgen.RebuildOrderPairsParams{
			TenantID: tenantID, Products: products, Since: since(orderWindow), MaxItems: maxOrderItems,
		})
		if err != nil {
			return fmt.Errorf("rebuild order pairs: %w", err)
		}
		views, err := q.RebuildViewPairs(ctx, dbgen.RebuildViewPairsParams{
			TenantID: tenantID, Products: products, Since: since(viewWindow), MinVisitors: minPairVisitors,
		})
		if err != nil {
			return fmt.Errorf("rebuild view pairs: %w", err)
		}
		saved, deleted = int(orders.Saved+views.Saved), int(orders.Deleted+views.Deleted)
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return saved, deleted, nil
}
