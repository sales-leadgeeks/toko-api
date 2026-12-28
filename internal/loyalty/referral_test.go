package loyalty

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

func (s *store) code(user pgtype.UUID) string {
	s.t.Helper()
	code, err := s.svc.referralCode(s.t.Context(), s.tenant, user)
	require.NoError(s.t, err)
	return code
}

// invited returns a customer who registered with the referrer's code.
func (s *store) invited(referrer pgtype.UUID) pgtype.UUID {
	s.t.Helper()
	user := s.customer()
	s.svc.RecordReferral(s.t.Context(), s.tenant, user, s.code(referrer))
	require.Equal(s.t, "pending", s.outcome(user))
	return user
}

// outcome is the status of the referral that brought a customer, with the reason of
// a rejection.
func (s *store) outcome(referee pgtype.UUID) string {
	return s.d.Str(`SELECT COALESCE((SELECT status || COALESCE(': ' || reason, '') FROM referrals WHERE tenant_id = $1 AND referee_id = $2), '')`, s.tenant, referee)
}

func (s *store) shipTo(order fx.Order, street, phone string) {
	s.t.Helper()
	s.exec(`UPDATE orders SET shipping_address = jsonb_build_object('phone', $2::text, 'addressLine1', $3::text, 'addressLine2', '', 'city', 'Kota Bandung', 'postalCode', '40111') WHERE id = $1`, order.ID, phone, street)
}

// buys delivers an order that is past the hold.
func (s *store) buys(user pgtype.UUID, goods int64) fx.Order {
	s.t.Helper()
	order := s.order(user, goods)
	s.deliveredDaysAgo(order, 15)
	return order
}

func TestReferralCodeIsMadeOnce(t *testing.T) {
	s := newStore(t)
	user := s.customer()
	codes := make([]string, 20)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			var err error
			codes[i], err = s.svc.referralCode(t.Context(), s.tenant, user)
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	for _, code := range codes {
		require.Equal(t, codes[0], code)
		require.Equal(t, code, normaliseCode(code))
	}
	require.NotEqual(t, codes[0], s.code(s.customer()))
}

func TestReferralEndpoint(t *testing.T) {
	s := newStore(t)
	user := s.customer()
	h := http.HandlerFunc((&Handler{Svc: s.svc}).GetReferral)
	get := func() web.Response {
		return web.Do(t, h, web.Caller{Tenant: s.tenant, User: user}, http.MethodGet, "/loyalty/referral", "")
	}
	s.exec(`INSERT INTO referrals(tenant_id, referrer_id, referee_id, status) VALUES ($1, $2, $3, 'rewarded'), ($1, $2, NULL, 'rewarded'), ($1, $2, NULL, 'pending'), ($1, $2, $4, 'rejected')`,
		s.tenant, user, s.customer(), s.customer())
	s.invited(user)
	res := get()
	require.Equal(t, http.StatusOK, res.Status, res.Raw)
	code := s.code(user)
	require.Equal(t, map[string]any{
		"code": code, "url": "https://shop.example.test/register?ref=" + code, "rewardPoints": 250.0, "minOrderAmount": 50_000.0,
		"holdDays": 14.0, "pending": 1.0, "rewarded": 2.0, "limit": 20.0,
	}, res.Get(t, "data"))

	for name, change := range map[string]func(){
		"the store gives no rewards":  func() { s.rules.Referral.Enabled = false },
		"the store has no program on": func() { s.rules.Enabled, s.rules.Referral.Enabled = false, true },
	} {
		change()
		s.save()
		res := get()
		require.Equal(t, http.StatusNotFound, res.Status, name)
		require.Equal(t, "FEATURE_DISABLED", res.Code(t), name)
	}
}

func TestCodesThatDoNotCount(t *testing.T) {
	s := newStore(t)
	referrer := s.customer()
	code := s.code(referrer)
	record := func(user pgtype.UUID, code string) string {
		s.svc.RecordReferral(t.Context(), s.tenant, user, code)
		return s.outcome(user)
	}
	require.Empty(t, record(referrer, code), "the own code")
	require.Empty(t, record(s.customer(), "ZZZZZZZZ"), "unknown")
	require.Empty(t, record(s.customer(), "\x00"), "malformed")
	elsewhere := s.d.Tenant()
	s.exec(`INSERT INTO referral_codes(tenant_id, user_id, code) VALUES ($1, $2, 'ELSEWHER')`, elsewhere, referrer)
	require.Empty(t, record(s.customer(), "ELSEWHER"), "of another store")

	friend := s.customer()
	require.Equal(t, "pending", record(friend, " "+strings.ToLower(code)+" "))
	second := s.customer()
	require.Equal(t, "pending", record(friend, s.code(second)))
	require.Equal(t, referrer.String(), s.d.Str(`SELECT referrer_id::text FROM referrals WHERE referee_id = $1`, friend), "the first code counts")

	s.exec(`UPDATE tenant_memberships SET status = 'SUSPENDED' WHERE user_id = $1`, second)
	require.Empty(t, record(s.customer(), s.code(second)), "of a suspended customer")
	s.svc.Features.Referrals = false
	require.Empty(t, record(s.customer(), code), "the feature is off")
	s.svc.Features.Referrals = true
	s.rules.Referral.Enabled = false
	s.save()
	require.Empty(t, record(s.customer(), code), "the store gives no rewards")
}

func TestReferralRewardWaitsForAnOrderThatStays(t *testing.T) {
	s := newStore(t)
	referrer := s.customer()
	friend := s.invited(referrer)

	s.buys(friend, 49_999) // too small
	first := s.order(friend, 60_000)
	s.deliveredDaysAgo(first, 13)
	s.run()
	require.Equal(t, "pending", s.outcome(friend))

	s.deliveredDaysAgo(first, 14)
	ret := s.d.Str(`INSERT INTO returns(tenant_id, order_id, user_id, reason) VALUES ($1, $2, $3, 'Damaged') RETURNING id::text`, s.tenant, first.ID, friend)
	s.run()
	require.Equal(t, "pending", s.outcome(friend), "a return is open")
	s.exec(`UPDATE returns SET status = 'REJECTED' WHERE id = $1`, ret)
	s.refund(first, 10_001) // leaves less than the minimum
	s.run()
	require.Equal(t, "pending", s.outcome(friend))
	require.Zero(t, s.points(referrer))

	second := s.buys(friend, 50_000)
	counts := s.run()
	require.Equal(t, 1, counts.ReferralsRewarded)
	require.Equal(t, "rewarded", s.outcome(friend))
	require.Equal(t, 1, s.d.Int(`SELECT count(*) FROM referrals WHERE referee_id = $1 AND order_id = $2 AND settled_at IS NOT NULL`, friend, second.ID))
	require.Equal(t, 250, s.points(referrer))
	require.Zero(t, s.lifetime(referrer), "a reward does not raise the tier")
	require.Equal(t, 1, s.inbox(referrer, NotifyReferralReward))
	require.NotContains(t, s.d.Str(`SELECT body || data::text FROM notifications WHERE user_id = $1`, referrer), friend.String())
	require.Equal(t, "bonus/referral", s.d.Str(`SELECT type || '/' || reference_type FROM loyalty_transactions WHERE user_id = $1`, referrer))

	s.buys(friend, 90_000)
	s.refund(second, 50_000) // after the hold the reward stays
	require.Zero(t, s.run().ReferralsRewarded)
	require.Equal(t, 250, s.points(referrer))
	s.requireLedger(referrer)
}

func TestReferralAbuse(t *testing.T) {
	s := newStore(t)
	referrer := s.customer()
	s.exec(`UPDATE users SET email = $2 || '.a@gmail.com', phone = '0812-0000-0001' WHERE id = $1`, referrer, "it"+fx.RandSuffix())
	name := strings.TrimSuffix(s.d.Str(`SELECT email::text FROM users WHERE id = $1`, referrer), ".a@gmail.com")
	s.shipTo(s.order(referrer, 1_000), "Jl. Mawar No. 12", "0812 0000 0002")
	s.exec(`INSERT INTO addresses(user_id, phone, city, address_line1) VALUES ($1, '0812 0000 0003', 'Bandung', 'Gang Melati 3')`, referrer)

	for want, prepare := range map[string]func(friend pgtype.UUID, order fx.Order){
		"same_email": func(friend pgtype.UUID, _ fx.Order) {
			s.exec(`UPDATE users SET email = $2 WHERE id = $1`, friend, name+"a+friend@googlemail.com")
		},
		"same_phone": func(friend pgtype.UUID, _ fx.Order) {
			s.exec(`UPDATE users SET phone = '+62 812 0000 0001' WHERE id = $1`, friend)
		},
		"same_phone ": func(_ pgtype.UUID, order fx.Order) { s.shipTo(order, "Jl. Kenanga 1", "62-812-0000-0003") },
		"same_address": func(_ pgtype.UUID, order fx.Order) {
			s.shipTo(order, "jalan mawar 12", "0812 1111 1111")
		},
		"same_address ": func(_ pgtype.UUID, order fx.Order) {
			s.shipTo(order, "Gg. Melati no 3", "0812 1111 1112")
		},
	} {
		friend := s.invited(referrer)
		prepare(friend, s.buys(friend, 80_000))
		require.Equal(t, 1, s.run().ReferralsRejected, want)
		require.Equal(t, "rejected: "+strings.TrimSpace(want), s.outcome(friend))
	}

	// Another order to the referrer's address says nothing about the one that counts.
	friend := s.invited(referrer)
	counted := s.buys(friend, 80_000)
	s.shipTo(counted, "Jl. Anggrek 5", "0812 2222 2222")
	s.deliveredDaysAgo(counted, 20)
	s.shipTo(s.buys(friend, 80_000), "Jl. Mawar 12", "0812 2222 2222")
	s.run()
	require.Equal(t, "rewarded", s.outcome(friend))

	// One friend with two accounts brings one reward.
	for _, prepare := range []func(again pgtype.UUID, order fx.Order){
		func(_ pgtype.UUID, order fx.Order) { s.shipTo(order, "Jl. Dahlia 9", "0812 2222 2222") },
		func(again pgtype.UUID, _ fx.Order) {
			s.exec(`UPDATE users SET email = (SELECT replace(email::text, '@', '+2@') FROM users WHERE id = $2) WHERE id = $1`, again, friend)
		},
	} {
		again := s.invited(referrer)
		prepare(again, s.buys(again, 80_000))
		s.run()
		require.Equal(t, "rejected: known_person", s.outcome(again))
	}
	require.Equal(t, 250, s.d.Int(`SELECT sum(points) FROM loyalty_transactions WHERE user_id = $1 AND type = 'bonus'`, referrer))
	s.requireLedger(referrer)
}

func TestReferralLimitHoldsUnderConcurrency(t *testing.T) {
	s := newStore(t)
	s.rules.Referral.Limit = 3
	s.save()
	referrer := s.customer()
	left := s.invited(referrer)
	s.buys(left, 80_000)
	s.run()
	require.Equal(t, 250, s.points(referrer))
	s.exec(`DELETE FROM users WHERE id = $1`, left)
	require.Equal(t, 1, s.d.Int(`SELECT count(*) FROM referrals WHERE referrer_id = $1 AND referee_id IS NULL AND status = 'rewarded'`, referrer), "still counts")

	for range 8 {
		s.buys(s.invited(referrer), 80_000)
	}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			_, err := s.svc.Run(t.Context())
			assert.NoError(t, err)
		})
	}
	// Two jobs that chose different referrals.
	due, err := s.d.Q.ListReferralsToSettle(t.Context(), referralsDue(s.tenant, pgtype.UUID{}, s.rules))
	require.NoError(t, err)
	for _, referral := range due {
		wg.Go(func() {
			_, err := s.svc.settleReferral(t.Context(), s.tenant, referral.ID, referral.ReferrerID, s.rules)
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	count := func(where string) int {
		return s.d.Int(`SELECT count(*) FROM referrals WHERE referrer_id = $1 AND `+where, referrer)
	}
	require.Equal(t, 3, count(`status = 'rewarded'`))
	require.Equal(t, 6, count(`status = 'rejected' AND reason = 'limit_reached'`))
	require.Equal(t, 750, s.points(referrer))
	require.Equal(t, 3, s.inbox(referrer, NotifyReferralReward))
	s.requireLedger(referrer)
}

func TestReferralRewardPaysWhatIsOwed(t *testing.T) {
	s := newStore(t)
	referrer := s.customer()
	o := s.order(referrer, 100_000)
	s.run()
	s.exec(`WITH spent AS (UPDATE loyalty_profiles SET points = 0 WHERE user_id = $1) INSERT INTO loyalty_transactions(user_id, type, points, balance, description) VALUES ($1, 'redeemed', -100, 0, 'x')`, referrer)
	s.refund(o, 100_000)
	s.buys(s.invited(referrer), 80_000)
	s.run()
	require.Equal(t, 150, s.points(referrer))
	s.requireLedger(referrer)
}
