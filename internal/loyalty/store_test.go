package loyalty

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/features"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

var bothOn = features.Set{LoyaltyProgram: true, Referrals: true}

// store is a store with a running program: 1 point per 1.000, tiers at 0, 1.000,
// 5.000 and 20.000, and 250 points for a referral.
type store struct {
	t      *testing.T
	d      *fx.DB
	svc    *Service
	tenant pgtype.UUID
	rules  Program
}

func newStore(t *testing.T) *store {
	d := fx.Open(t)
	tenant := d.Tenant()
	s := &store{t: t, d: d, tenant: tenant, rules: defaultProgram(), svc: &Service{
		Q: d.Q, Pool: d.Pool, Features: bothOn, Stores: []uuid.UUID{tenant.Bytes}, StorefrontURL: "https://shop.example.test",
	}}
	s.rules.Enabled, s.rules.Referral.Enabled = true, true
	s.save()
	// Tests deliver orders in the past, to get over the hold of a referral.
	s.exec(`UPDATE loyalty_programs SET config = jsonb_set(config, '{enabledAt}', to_jsonb(now() - interval '1 year')) WHERE tenant_id = $1`, s.tenant)
	return s
}

func (s *store) save() {
	s.t.Helper()
	_, _, err := s.svc.saveProgram(s.t.Context(), s.tenant, s.rules)
	require.NoError(s.t, err)
}

func (s *store) exec(sql string, args ...any) {
	s.t.Helper()
	_, err := s.d.Pool.Exec(context.Background(), sql, args...)
	require.NoError(s.t, err, sql)
}

func (s *store) run() Counts {
	s.t.Helper()
	counts, err := s.svc.Run(s.t.Context())
	require.NoError(s.t, err)
	return counts
}

func (s *store) customer() pgtype.UUID {
	s.t.Helper()
	user, _ := s.d.User()
	s.exec(`INSERT INTO tenant_memberships(tenant_id, user_id, role, status) VALUES ($1, $2, 'CUSTOMER', 'ACTIVE') ON CONFLICT DO NOTHING`, s.tenant, user)
	return user
}

// order seeds a paid order with this much for the goods, plus shipping and tax,
// delivered a moment ago.
func (s *store) order(user pgtype.UUID, goods int64) fx.Order {
	s.t.Helper()
	order := s.d.Order(fx.OrderOpts{
		TenantID: s.tenant, UserID: user, Status: dbgen.OrderStatusDELIVERED, Total: goods + 5_000,
		PaymentStatus: dbgen.PaymentStatusPAID, PaymentExpiresAt: time.Now(),
	})
	s.exec(`UPDATE orders SET pricing_discount = 5000, pricing_shipping = 18000, pricing_tax = 700, pricing_total = $2::bigint + 18700 WHERE id = $1`, order.ID, goods)
	s.exec(`UPDATE payments SET amount = $2::bigint + 18700 WHERE id = $1`, order.PaymentID, goods)
	return order
}

func (s *store) deliveredDaysAgo(order fx.Order, days int) {
	s.t.Helper()
	s.exec(`UPDATE orders SET updated_at = now() - make_interval(days => $2) WHERE id = $1`, order.ID, days)
}

// refund records a settled refund of an order, as AdminRefund leaves it.
func (s *store) refund(order fx.Order, amount int64) {
	s.t.Helper()
	ret := s.d.Str(`INSERT INTO returns(tenant_id, order_id, reason, status) VALUES ($1, $2, 'Damaged', 'REFUNDED') RETURNING id::text`, s.tenant, order.ID)
	s.exec(`INSERT INTO refunds(tenant_id, return_id, order_id, payment_id, provider, provider_ref, amount, status, settled_at) VALUES ($1, $2, $3, $4, 'stub', 'x', $5, 'SUCCEEDED', now())`,
		s.tenant, ret, order.ID, order.PaymentID, amount)
}

func (s *store) points(user pgtype.UUID) int {
	return s.d.Int(`SELECT COALESCE((SELECT points FROM loyalty_profiles WHERE user_id = $1), 0)`, user)
}

func (s *store) lifetime(user pgtype.UUID) int {
	return s.d.Int(`SELECT COALESCE((SELECT lifetime_points FROM loyalty_profiles WHERE user_id = $1), 0)`, user)
}

func (s *store) inbox(user pgtype.UUID, kind string) int {
	return s.d.Int(`SELECT count(*) FROM notifications WHERE user_id = $1 AND tenant_id = $2 AND type = $3`, user, s.tenant, kind)
}

// requireLedger checks what must hold at any time: the balance is the sum of the
// ledger, every row shows the balance after it, and an order never loses more than
// it earned.
func (s *store) requireLedger(user pgtype.UUID) {
	s.t.Helper()
	require.Equal(s.t, s.points(user), s.d.Int(`SELECT COALESCE(sum(points), 0) FROM loyalty_transactions WHERE user_id = $1`, user), "the balance is the sum of the ledger")
	require.Zero(s.t, s.d.Int(`SELECT count(*) FROM loyalty_transactions WHERE user_id = $1 AND balance < 0`, user))
	require.Zero(s.t, s.d.Int(`
		SELECT count(*) FROM loyalty_order_points p
		WHERE p.user_id = $1 AND (
			p.earned <> (SELECT COALESCE(sum(points), 0) FROM loyalty_transactions t WHERE t.reference_id = p.order_id AND t.type = 'earned')
			OR p.reversed < (SELECT COALESCE(-sum(points), 0) FROM loyalty_transactions t WHERE t.reference_id = p.order_id AND t.type = 'adjusted'))`, user))
	require.Equal(s.t, s.lifetime(user), s.d.Int(`SELECT COALESCE(sum(earned - reversed), 0) FROM loyalty_order_points WHERE user_id = $1`, user))
}
