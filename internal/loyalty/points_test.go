package loyalty

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/features"
	"github.com/noah-isme/backend-toko/internal/order"
	"github.com/noah-isme/backend-toko/internal/payment"
	"github.com/noah-isme/backend-toko/internal/platform"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/shipping"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

func TestDeliveredOrdersEarnOnce(t *testing.T) {
	s := newStore(t)
	user := s.customer()
	first := s.order(user, 999_999) // 999 points, bronze
	require.Equal(t, 1, s.run().OrdersCredited)
	require.Equal(t, 999, s.points(user), "goods only, rounded down")
	require.Zero(t, s.run().OrdersCredited)
	require.Equal(t, 999, s.points(user))
	require.Equal(t, 1, s.inbox(user, NotifyPointsEarned))
	require.JSONEq(t, `{"orderId":"`+first.ID.String()+`","points":999}`, s.d.Str(`SELECT data::text FROM notifications WHERE user_id = $1`, user))

	s.order(user, 1_000) // the point that reaches silver is still earned as bronze
	s.run()
	require.Equal(t, 1_000, s.points(user))
	s.order(user, 100_000)
	s.run()
	require.Equal(t, 1_125, s.points(user), "silver before the order")
	require.Equal(t, "silver", s.d.Str(`SELECT tier FROM loyalty_profiles WHERE user_id = $1`, user))

	s.order(user, 400) // nothing to earn, and looked at once
	require.Equal(t, 1, s.run().OrdersCredited)
	require.Zero(t, s.run().OrdersCredited)
	require.Equal(t, 1_125, s.points(user))
	require.Equal(t, 3, s.inbox(user, NotifyPointsEarned))
	s.requireLedger(user)
}

func TestWhichOrdersEarn(t *testing.T) {
	s := newStore(t)
	user := s.customer()
	old := s.order(user, 100_000)
	s.exec(`UPDATE loyalty_programs SET config = jsonb_set(config, '{enabledAt}', to_jsonb(now())) WHERE tenant_id = $1`, s.tenant)
	s.exec(`UPDATE orders SET created_at = now() - interval '2 years' WHERE id = $1`, s.order(user, 50_000).ID) // ordered before, delivered now
	s.deliveredDaysAgo(old, 1)
	for _, status := range []dbgen.OrderStatus{dbgen.OrderStatusPENDINGPAYMENT, dbgen.OrderStatusPAID, dbgen.OrderStatusOUTFORDELIVERY, dbgen.OrderStatusCANCELLED, dbgen.OrderStatusEXPIRED} {
		s.d.Order(fx.OrderOpts{TenantID: s.tenant, UserID: user, Status: status, Total: 100_000})
	}
	guest := s.order(user, 100_000)
	s.exec(`UPDATE orders SET user_id = NULL WHERE id = $1`, guest.ID)
	other := s.d.Tenant() // has no program
	s.d.Order(fx.OrderOpts{TenantID: other, UserID: user, Status: dbgen.OrderStatusDELIVERED, Total: 100_000})
	s.run()
	require.Equal(t, 50, s.points(user))

	// Switched off and on again: what was delivered in between earns nothing.
	enabledAt := func() string {
		return s.d.Str(`SELECT config->>'enabledAt' FROM loyalty_programs WHERE tenant_id = $1`, s.tenant)
	}
	before := enabledAt()
	s.rules.Earning.Amount = 500
	s.save()
	require.Equal(t, before, enabledAt(), "changing the rules does not move the start")
	s.rules.Enabled = false
	s.save()
	s.order(user, 100_000)
	require.Zero(t, s.run().OrdersCredited)
	s.rules.Enabled = true
	s.save()
	require.NotEqual(t, before, enabledAt())
	require.Zero(t, s.run().OrdersCredited)
	s.order(user, 1_000)
	s.run()
	require.Equal(t, 52, s.points(user), "with the new rules")
	s.requireLedger(user)
}

func TestNothingHappensWithTheFlagOff(t *testing.T) {
	s := newStore(t)
	user := s.customer()
	s.exec(`INSERT INTO loyalty_profiles(user_id, points, lifetime_points, tier, tier_progress, next_tier_threshold, next_tier_name) VALUES ($1, 700, 7000, 'bronze', 12, 4000, 'gold')`, user)
	s.order(user, 100_000)
	profile := func() Profile {
		p, err := s.svc.GetProfileIn(t.Context(), s.tenant, user)
		require.NoError(t, err)
		p.JoinedAt = pgtype.Timestamptz{}
		return p
	}
	stored := Profile{UserID: user, Points: 700, LifetimePoints: 7000, Tier: "bronze", TierProgress: 12, NextTierThreshold: 4000, NextTierName: "gold"}

	s.svc.Features = features.Set{}
	require.Equal(t, Counts{}, s.run())
	require.Equal(t, 700, s.points(user))
	require.Equal(t, stored, profile(), "as stored")
	stranger := s.customer()
	_, err := s.svc.GetProfileIn(t.Context(), s.tenant, stranger)
	require.Error(t, err, "no profile is created")

	s.svc.Features = bothOn
	s.rules.Enabled = false
	s.save()
	require.Equal(t, stored, profile(), "a store that has not switched it on")
	s.rules.Enabled = true
	s.save()
	require.Equal(t, Profile{UserID: user, Points: 700, LifetimePoints: 7000, Tier: "gold", TierProgress: 13, NextTierThreshold: 20_000, NextTierName: "platinum"}, profile())
	fresh, err := s.svc.GetProfileIn(t.Context(), s.tenant, stranger)
	require.NoError(t, err)
	require.Equal(t, "bronze", fresh.Tier)
	require.Zero(t, fresh.Points)
	require.True(t, fresh.JoinedAt.Valid)
}

// Every way an order becomes DELIVERED ends in the same place.
func TestEveryWayToDeliverEarns(t *testing.T) {
	s := newStore(t)
	staff := web.Caller{Tenant: s.tenant, User: s.customer(), Role: rbac.RoleOwner}
	admin := &order.AdminHandler{Q: s.d.Q, Pool: s.d.Pool}
	router := chi.NewRouter()
	router.Patch("/orders/{id}/status", admin.PatchStatus)
	router.Post("/orders/bulk/status", admin.BulkStatus)
	tracking := &shipping.Service{Q: s.d.Q}
	for name, deliver := range map[string]func(id pgtype.UUID){
		"staff": func(id pgtype.UUID) {
			res := web.Do(t, router, staff, http.MethodPatch, "/orders/"+id.String()+"/status", `{"status":"DELIVERED"}`)
			require.Equal(t, http.StatusNoContent, res.Status, res.Raw)
		},
		"bulk": func(id pgtype.UUID) {
			res := web.Do(t, router, staff, http.MethodPost, "/orders/bulk/status", `{"orderIds":["`+id.String()+`"],"status":"DELIVERED"}`)
			require.Equal(t, http.StatusOK, res.Status, res.Raw)
		},
		// The courier webhook and the tracking job both end in AppendEvent. Silent
		// events are not announced on the bus.
		"courier": func(id pgtype.UUID) {
			s.exec(`INSERT INTO shipments(order_id, tenant_id, status, last_status) VALUES ($1, $2, 'OUT_FOR_DELIVERY', 'OUT_FOR_DELIVERY')`, id, s.tenant)
			for range 2 {
				_, _, err := tracking.AppendEventOpts(t.Context(), id, dbgen.ShipmentStatusDELIVERED, nil, nil, nil, nil, shipping.AppendOptions{Silent: true})
				require.NoError(t, err)
			}
		},
	} {
		user := s.customer()
		o := s.order(user, 100_000)
		s.exec(`UPDATE orders SET status = 'OUT_FOR_DELIVERY' WHERE id = $1`, o.ID)
		s.run()
		require.Zero(t, s.points(user), name)
		deliver(o.ID)
		require.Equal(t, "DELIVERED", s.d.OrderStatus(o.ID), name)
		s.run()
		s.run()
		require.Equal(t, 100, s.points(user), name)
	}
}

func TestRefundsTakePointsBackInProportion(t *testing.T) {
	s := newStore(t)
	user := s.customer()
	o := s.order(user, 100_000)
	s.run()
	require.Equal(t, 100, s.points(user))
	s.refund(o, 33_333)
	require.Equal(t, 1, s.run().CustomersSettled)
	require.Equal(t, 66, s.points(user), "66.667 of the money stays: 66 points")
	require.Equal(t, 66, s.lifetime(user))
	require.Zero(t, s.run().CustomersSettled, "once per refund")
	s.refund(o, 33_333)
	s.run()
	require.Equal(t, 33, s.points(user), "no rounding error adds up")
	s.refund(o, 52_034) // the rest, with shipping and tax
	s.run()
	require.Zero(t, s.points(user))
	require.Equal(t, 100, s.d.Int(`SELECT reversed FROM loyalty_order_points WHERE order_id = $1`, o.ID), "never more than it earned")
	s.requireLedger(user)

	// Refunded before the job saw the order.
	early := s.order(user, 100_000)
	s.refund(early, 100_000)
	partly := s.order(user, 100_000)
	s.refund(partly, 50_000)
	s.run()
	require.Equal(t, 50, s.points(user))
	require.Equal(t, 1, s.d.Int(`SELECT count(*) FROM notifications WHERE user_id = $1 AND data->>'points' = '50'`, user))
	require.Zero(t, s.d.Int(`SELECT count(*) FROM notifications WHERE user_id = $1 AND data->>'orderId' = $2`, user, early.ID.String()), "nothing was gained")

	// A refund that is under way or failed does not count.
	open := s.order(user, 10_000)
	s.refund(open, 10_000)
	s.exec(`UPDATE refunds SET settled_at = NULL, status = 'PENDING' WHERE order_id = $1`, open.ID)
	s.run()
	require.Equal(t, 60, s.points(user))

	// Refunds count in a store that has switched the program off.
	s.rules.Enabled = false
	s.save()
	s.exec(`UPDATE refunds SET settled_at = now(), status = 'SUCCEEDED' WHERE order_id = $1`, open.ID)
	s.run()
	require.Equal(t, 50, s.points(user))
	s.requireLedger(user)
}

// earn, redeem, refund: the reward has to be paid with the next points.
func TestSpentPointsAreOwed(t *testing.T) {
	s := newStore(t)
	reward := "it-reward-" + fx.RandSuffix()
	s.exec(`INSERT INTO loyalty_rewards(name, points_cost) VALUES ($1, 80)`, reward)
	t.Cleanup(func() {
		_, _ = s.d.Pool.Exec(context.Background(), `DELETE FROM loyalty_rewards WHERE name = $1`, reward)
	})
	redeem := func(user pgtype.UUID) string {
		_, err := s.svc.Redeem(t.Context(), user, reward, "")
		var app *common.AppError
		if errors.As(err, &app) {
			return app.Code
		}
		require.NoError(t, err)
		return ""
	}
	user := s.customer()
	first := s.order(user, 100_000)
	s.run()
	require.Empty(t, redeem(user))
	require.Equal(t, 20, s.points(user))
	s.refund(first, 100_000)
	s.run()
	require.Zero(t, s.points(user), "never below zero")
	require.Zero(t, s.lifetime(user), "the tier falls at once")

	// The 80 points owed come out of the next orders before anything can be spent.
	s.order(user, 50_000)
	s.run()
	require.Zero(t, s.points(user))
	require.Equal(t, "INSUFFICIENT_POINTS", redeem(user))
	require.Equal(t, 1, s.inbox(user, NotifyPointsEarned), "no news about points that are gone")
	s.order(user, 100_000)
	s.run()
	require.Equal(t, 70, s.points(user))
	require.Equal(t, 150, s.lifetime(user))
	require.Equal(t, 100, s.d.Int(`SELECT -sum(points) FROM loyalty_transactions WHERE user_id = $1 AND type = 'adjusted' AND reference_id = $2`, user, first.ID))
	s.requireLedger(user)

	// A refund that the job has not seen yet is taken back before points are spent.
	quick := s.customer()
	o := s.order(quick, 100_000)
	s.run()
	s.refund(o, 100_000)
	require.Equal(t, "INSUFFICIENT_POINTS", redeem(quick))
	require.Zero(t, s.points(quick))
	s.requireLedger(quick)
}

// The balance belongs to the person, the rules to the store (ADR-012).
func TestTwoStoresShareOneBalance(t *testing.T) {
	a := newStore(t)
	b := &store{t: t, d: a.d, svc: a.svc, tenant: a.d.Tenant(), rules: defaultProgram()}
	b.rules.Enabled = true
	b.rules.Tiers = []Tier{{"bronze", 0, 10_000}, {"gold", 100, 20_000}}
	b.save()
	a.svc.Stores = append(a.svc.Stores, b.tenant.Bytes)
	user := a.customer()
	first := a.order(user, 100_000)
	a.run()
	require.Equal(t, 100, a.points(user))
	b.order(user, 10_000)
	a.run()
	require.Equal(t, 120, a.points(user), "gold in the other store")
	for s, want := range map[*store]string{a: "bronze", b: "gold"} {
		p, err := s.svc.GetProfileIn(t.Context(), s.tenant, user)
		require.NoError(t, err)
		require.Equal(t, want, p.Tier)
	}
	a.refund(first, 100_000)
	a.run()
	require.Equal(t, 20, a.points(user))
	a.requireLedger(user)
}

// Anybody can open a store. Its owner must not be able to make points.
func TestOnlyNamedStoresGivePoints(t *testing.T) {
	s := newStore(t)
	user := s.customer()
	s.order(user, 100_000)
	for name, stores := range map[string][]uuid.UUID{"another store is named": {uuid.New()}, "the default store": nil} {
		s.svc.Stores = stores
		require.Zero(t, s.run().OrdersCredited, name)
		p, _, err := s.svc.program(t.Context(), s.tenant)
		require.NoError(t, err)
		require.False(t, p.Enabled, name)
	}
	s.svc.Stores = nil
	var fallback pgtype.UUID
	require.NoError(t, fallback.Scan(s.d.Str(`SELECT id::text FROM tenants WHERE slug = 'default'`)))
	allowed, err := s.svc.mayRunProgram(t.Context(), fallback)
	require.NoError(t, err)
	require.True(t, allowed)

	s.svc.Stores = []uuid.UUID{s.tenant.Bytes}
	s.run()
	require.Equal(t, 100, s.points(user))
}

func TestLargestBalance(t *testing.T) {
	s := newStore(t)
	user := s.customer()
	s.exec(`INSERT INTO loyalty_profiles(user_id, points, lifetime_points) VALUES ($1, 2147483600, 2147483600)`, user)
	s.order(user, 100_000)
	s.run()
	require.Equal(t, 2_147_483_647, s.points(user))
	s.order(user, 100_000)
	s.run()
	require.Equal(t, 2_147_483_647, s.points(user))
}

func TestDeletedAccountKeepsNoPoints(t *testing.T) {
	s := newStore(t)
	user := s.customer()
	o := s.order(user, 100_000)
	s.run()
	s.exec(`DELETE FROM users WHERE id = $1`, user)
	s.refund(o, 100_000)
	require.Equal(t, Counts{}, s.run())
	done, err := s.svc.creditOrder(t.Context(), s.tenant, o.ID, user, s.rules)
	require.NoError(t, err)
	require.False(t, done)
}

// Jobs that overlap, customers who spend, and refunds of the same orders.
func TestLedgerHoldsUnderConcurrency(t *testing.T) {
	s := newStore(t)
	reward := "it-reward-" + fx.RandSuffix()
	s.exec(`INSERT INTO loyalty_rewards(name, points_cost) VALUES ($1, 30)`, reward)
	t.Cleanup(func() {
		_, _ = s.d.Pool.Exec(context.Background(), `DELETE FROM loyalty_rewards WHERE name = $1`, reward)
	})
	users := []pgtype.UUID{s.customer(), s.customer(), s.customer()}
	var orders []fx.Order
	refunded := map[pgtype.UUID]int64{}
	var mu sync.Mutex
	for range 12 {
		for _, user := range users {
			orders = append(orders, s.order(user, 40_000))
		}
	}
	var wg sync.WaitGroup
	for worker := range 4 {
		wg.Go(func() {
			for range 6 {
				_, err := s.svc.Run(t.Context())
				assert.NoError(t, err)
			}
		})
		wg.Go(func() {
			for range 25 {
				_, err := s.svc.Redeem(t.Context(), users[rand.IntN(len(users))], reward, "")
				var app *common.AppError
				if err != nil {
					assert.True(t, errors.As(err, &app), "%v", err)
				}
			}
		})
		wg.Go(func() {
			for i := worker; i < len(orders); i += 6 { // some orders are refunded twice
				amount := rand.Int64N(25_000) + 1
				ret := s.d.Str(`INSERT INTO returns(tenant_id, order_id, reason, status) VALUES ($1, $2, 'Damaged', 'REFUNDED') RETURNING id::text`, s.tenant, orders[i].ID)
				_, err := s.d.Pool.Exec(t.Context(), `INSERT INTO refunds(tenant_id, return_id, order_id, provider, amount, settled_at) VALUES ($1, $2, $3, 'stub', $4, now())`, s.tenant, ret, orders[i].ID, amount)
				assert.NoError(t, err)
				mu.Lock()
				refunded[orders[i].ID] += amount
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	s.run()
	require.Equal(t, len(orders), s.d.Int(`SELECT count(*) FROM loyalty_order_points WHERE tenant_id = $1 AND earned = 40`, s.tenant))
	for _, o := range orders {
		kept := 40 * max(40_000-refunded[o.ID], 0) / 40_000
		require.EqualValues(t, 40-kept, s.d.Int(`SELECT reversed FROM loyalty_order_points WHERE order_id = $1`, o.ID))
	}
	for _, user := range users {
		s.requireLedger(user)
	}
	require.Equal(t, Counts{}, s.run(), "nothing is left to do")
}

type refundGateway struct{ payment.Provider }

func (refundGateway) Refund(context.Context, payment.RefundRequest) (payment.RefundResult, error) {
	return payment.RefundResult{ProviderRef: "r-1", Status: payment.RefundStatusSucceeded}, nil
}

// The refund staff make for a return is what the job sees.
func TestAdminRefundTakesPointsBack(t *testing.T) {
	s := newStore(t)
	user := s.customer()
	o := s.order(user, 100_000)
	s.run()
	h := &platform.Handler{Pool: s.d.Pool, Providers: map[string]payment.Provider{"stub": refundGateway{}}}
	router := chi.NewRouter()
	router.Post("/returns/{returnId}/refund", h.AdminRefund)
	ret := s.d.Str(`INSERT INTO returns(tenant_id, order_id, user_id, reason, status) VALUES ($1, $2, $3, 'Damaged', 'RECEIVED') RETURNING id::text`, s.tenant, o.ID, user)
	staff := web.Caller{Tenant: s.tenant, User: s.customer(), Role: rbac.RoleOwner}
	res := web.Do(t, router, staff, http.MethodPost, "/returns/"+ret+"/refund", `{"amount":40000}`)
	require.Equal(t, http.StatusOK, res.Status, res.Raw)
	s.run()
	require.Equal(t, 60, s.points(user))
	require.Equal(t, fmt.Sprintf("Poin ditarik karena pengembalian dana pesanan %s", s.d.Str(`SELECT order_number FROM orders WHERE id = $1`, o.ID)),
		s.d.Str(`SELECT description FROM loyalty_transactions WHERE user_id = $1 AND type = 'adjusted'`, user))
	s.requireLedger(user)
}
