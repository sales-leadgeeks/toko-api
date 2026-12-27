//go:build integration

package reservation_test

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/reservation"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/voucher"
)

type usageCase struct {
	d       *fx.DB
	tenant  pgtype.UUID
	user    pgtype.UUID
	voucher pgtype.UUID
	code    string
}

func newUsageCase(t *testing.T, usedCount int) usageCase {
	d := fx.Open(t)
	c := usageCase{d: d, tenant: d.Tenant(), code: "IT" + fx.RandSuffix()}
	c.user, _ = d.User()
	require.NoError(t, d.Pool.QueryRow(context.Background(),
		`INSERT INTO vouchers(code, value, used_count, usage_limit, tenant_id) VALUES ($1, 1000, $2, $2, $3) RETURNING id`,
		c.code, usedCount, c.tenant).Scan(&c.voucher))
	return c
}

func (c usageCase) order(t *testing.T, usageStatus string) pgtype.UUID {
	id := c.d.Order(fx.OrderOpts{TenantID: c.tenant, UserID: c.user, VoucherCode: c.code}).ID
	if usageStatus != "" {
		_, err := c.d.Pool.Exec(context.Background(),
			`INSERT INTO voucher_usages(voucher_id, user_id, order_id, amount, status) VALUES ($1, $2, $3, 1000, $4)`, c.voucher, c.user, id, usageStatus)
		require.NoError(t, err)
	}
	return id
}

func (c usageCase) inTx(fn func(q *dbgen.Queries) error) error {
	return pgx.BeginFunc(context.Background(), c.d.Pool, func(tx pgx.Tx) error { return fn(c.d.Q.WithTx(tx)) })
}

func (c usageCase) usedCount() int {
	return c.d.Int(`SELECT used_count FROM vouchers WHERE id = $1`, c.voucher)
}

func (c usageCase) usage(orderID pgtype.UUID) string {
	return c.d.Str(`SELECT status FROM voucher_usages WHERE order_id = $1`, orderID)
}

func TestReleaseOrderGivesBackAReservedVoucherOnce(t *testing.T) {
	c := newUsageCase(t, 2)
	reserved, paid := c.order(t, "RESERVED"), c.order(t, "USED")

	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = c.inTx(func(q *dbgen.Queries) error {
				for _, id := range []pgtype.UUID{reserved, paid} {
					if _, err := reservation.ReleaseOrder(context.Background(), q, id, dbgen.InventoryReservationStatusRELEASED); err != nil {
						return err
					}
				}
				return nil
			})
		}()
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, "RELEASED", c.usage(reserved))
	require.Equal(t, "USED", c.usage(paid), "a paid order keeps its use")
	require.Equal(t, 1, c.usedCount())
}

func TestSettlementCountsEachPaidOrderOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		usage     string
		wantCount int
	}{
		"reserved at checkout": {usage: "RESERVED", wantCount: 2},
		"no reservation":       {usage: "", wantCount: 3},
		"already used":         {usage: "USED", wantCount: 2},
		"released before":      {usage: "RELEASED", wantCount: 3},
	} {
		t.Run(name, func(t *testing.T) {
			// The usage limit equals used_count: a paid order is settled anyway.
			c := newUsageCase(t, 2)
			order := c.order(t, tc.usage)
			svc := &voucher.Service{DefaultPerUserLimit: 1}
			for range 2 {
				require.NoError(t, c.inTx(func(q *dbgen.Queries) error {
					return svc.SettleTx(context.Background(), q, c.tenant, c.code, order, c.user, 1000)
				}))
			}
			require.Equal(t, "USED", c.usage(order))
			require.Equal(t, tc.wantCount, c.usedCount())
		})
	}
}
