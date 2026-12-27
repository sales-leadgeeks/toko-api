package loyalty_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/loyalty"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

type redeemCase struct {
	d      *fx.DB
	svc    *loyalty.Service
	user   pgtype.UUID
	reward string
}

// newRedeemCase gives a customer the points, and creates a 500-point reward.
func newRedeemCase(t *testing.T, points int) redeemCase {
	d := fx.Open(t)
	c := redeemCase{d: d, svc: &loyalty.Service{Q: d.Q}, reward: "it-reward-" + fx.RandSuffix()}
	c.user, _ = d.User()
	ctx := context.Background()
	_, err := d.Pool.Exec(ctx, `INSERT INTO loyalty_profiles(user_id, points, lifetime_points) VALUES ($1, $2, $2)`, c.user, points)
	require.NoError(t, err)
	_, err = d.Pool.Exec(ctx, `INSERT INTO loyalty_rewards(name, points_cost) VALUES ($1, 500)`, c.reward)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = d.Pool.Exec(ctx, `DELETE FROM loyalty_rewards WHERE name = $1`, c.reward) })
	return c
}

func (c redeemCase) points() int {
	return c.d.Int(`SELECT points FROM loyalty_profiles WHERE user_id = $1`, c.user)
}

func (c redeemCase) ledger() int {
	return c.d.Int(`SELECT count(*) FROM loyalty_transactions WHERE user_id = $1`, c.user)
}

func (c redeemCase) concurrently(n int, key string) []error {
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = c.svc.Redeem(context.Background(), c.user, c.reward, key)
		}()
	}
	close(start)
	wg.Wait()
	return errs
}

func requireCode(t *testing.T, err error, status int, code string) map[string]any {
	t.Helper()
	var app *common.AppError
	require.True(t, errors.As(err, &app), "got %v", err)
	require.Equal(t, code, app.Code)
	require.Equal(t, status, app.HTTPStatus)
	details, _ := app.Details.(map[string]any)
	return details
}

func TestConcurrentRedemptionsSpendEachPointOnce(t *testing.T) {
	c := newRedeemCase(t, 1200) // enough for two
	ok := 0
	for _, err := range c.concurrently(10, "") {
		if err == nil {
			ok++
			continue
		}
		requireCode(t, err, http.StatusBadRequest, "INSUFFICIENT_POINTS")
	}
	require.Equal(t, 2, ok)
	require.Equal(t, 200, c.points())
	require.Equal(t, 2, c.ledger())
	require.Equal(t, 1200-c.points(), c.d.Int(`SELECT -SUM(points) FROM loyalty_transactions WHERE user_id = $1`, c.user))
}

func TestRedemptionWithOneKeyHappensOnce(t *testing.T) {
	c := newRedeemCase(t, 500) // the replay must work with nothing left
	for _, err := range c.concurrently(8, "key-1") {
		require.NoError(t, err)
	}
	require.Equal(t, 0, c.points())
	require.Equal(t, 1, c.ledger())

	_, err := c.svc.Redeem(context.Background(), c.user, "another-reward", "key-1")
	requireCode(t, err, http.StatusUnprocessableEntity, "IDEMPOTENCY_KEY_REUSED")

	// The key belongs to one customer.
	other := newRedeemCase(t, 500)
	out, err := other.svc.Redeem(context.Background(), other.user, other.reward, "key-1")
	require.NoError(t, err)
	require.False(t, out.Replayed)
}

func TestRedeemRefusals(t *testing.T) {
	c := newRedeemCase(t, 499)
	ctx := context.Background()
	_, err := c.svc.Redeem(ctx, c.user, c.reward, "")
	details := requireCode(t, err, http.StatusBadRequest, "INSUFFICIENT_POINTS")
	require.EqualValues(t, 500, details["required"])
	require.EqualValues(t, 499, details["available"])
	_, err = c.svc.Redeem(ctx, c.user, "no-such-reward", "")
	requireCode(t, err, http.StatusBadRequest, "INVALID_REWARD")
	_, err = c.svc.Redeem(ctx, c.user, c.reward, "bad key")
	requireCode(t, err, http.StatusBadRequest, "IDEMPOTENCY_KEY_INVALID")
	noProfile, _ := c.d.User()
	_, err = c.svc.Redeem(ctx, noProfile, c.reward, "")
	requireCode(t, err, http.StatusNotFound, "NOT_FOUND")
	require.Equal(t, 499, c.points())
	require.Equal(t, 0, c.ledger())
}

func TestBalanceCannotBecomeNegative(t *testing.T) {
	c := newRedeemCase(t, 10)
	_, err := c.d.Pool.Exec(context.Background(), `UPDATE loyalty_profiles SET points = -1 WHERE user_id = $1`, c.user)
	require.ErrorContains(t, err, "loyalty_profiles_points_nonnegative")
}

// The storefront reads null for a missing reference, and no next tier at all for
// the highest one.
func TestLoyaltyResponses(t *testing.T) {
	c := newRedeemCase(t, 1000)
	h := &loyalty.Handler{Svc: c.svc}
	call := func(handler http.HandlerFunc, method, target, body, key string) (*httptest.ResponseRecorder, map[string]any) {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		rec := httptest.NewRecorder()
		handler(rec, req.WithContext(common.WithUserID(req.Context(), fx.UUIDString(c.user))))
		var out map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
		return rec, out
	}
	redeem := `{"reward_id":"` + c.reward + `"}`

	rec, out := call(h.RedeemReward, http.MethodPost, "/loyalty/redeem", redeem, "k")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Empty(t, rec.Header().Get("Idempotent-Replayed"))
	require.EqualValues(t, 500, out["remaining_points"])
	tx := out["transaction"].(map[string]any)
	require.EqualValues(t, -500, tx["points"])
	require.Nil(t, tx["reference_id"])
	require.Equal(t, "promo", tx["reference_type"])

	rec, again := call(h.RedeemReward, http.MethodPost, "/loyalty/redeem", redeem, "k")
	require.Equal(t, "true", rec.Header().Get("Idempotent-Replayed"))
	require.Equal(t, out, again)

	_, profile := call(h.GetProfile, http.MethodGet, "/loyalty/profile", "", "")
	require.NotContains(t, profile, "next_tier_name")
	require.NotContains(t, profile, "next_tier_threshold")

	_, list := call(h.GetTransactions, http.MethodGet, "/loyalty/transactions?type=redeemed&limit=500", "", "")
	require.Len(t, list["data"], 1)
	require.Equal(t, map[string]any{"page": 1.0, "limit": 100.0, "total": 1.0, "total_pages": 1.0}, list["meta"])
	_, list = call(h.GetTransactions, http.MethodGet, "/loyalty/transactions?type=earned&limit=5", "", "")
	require.Equal(t, []any{}, list["data"])
	require.EqualValues(t, 5, list["meta"].(map[string]any)["limit"])
	rec, _ = call(h.GetTransactions, http.MethodGet, "/loyalty/transactions?type=nope", "", "")
	require.Equal(t, http.StatusBadRequest, rec.Code)
}
