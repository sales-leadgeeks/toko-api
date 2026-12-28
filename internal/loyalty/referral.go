package loyalty

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/obs"
)

// Outcomes of a referral. All but rewarded are the reason of a rejection. The
// reason is for staff: customers only see how many referrals wait and how many
// were rewarded.
const (
	outcomeRewarded     = "rewarded"
	outcomeSameEmail    = "same_email"
	outcomeSamePhone    = "same_phone"
	outcomeSameAddress  = "same_address"
	outcomeKnownPerson  = "known_person"
	outcomeLimitReached = "limit_reached"
)

const (
	// codeAlphabet has no I, L, O, 0 and 1: people read codes aloud and copy them by hand.
	codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	codeLength   = 8
)

func newCode() string {
	code := make([]byte, 0, codeLength)
	var random [1]byte
	for len(code) < codeLength {
		_, _ = rand.Read(random[:]) // never fails
		// Bytes past the last full round of the alphabet would favour its start.
		if n := int(random[0]); n < 256/len(codeAlphabet)*len(codeAlphabet) {
			code = append(code, codeAlphabet[n%len(codeAlphabet)])
		}
	}
	return string(code)
}

// normaliseCode returns the code as it is stored, or "" for one we never gave out.
func normaliseCode(raw string) string {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if len(code) != codeLength || strings.Trim(code, codeAlphabet) != "" {
		return ""
	}
	return code
}

// referralCode returns the customer's code in a store and creates it on first use.
func (s *Service) referralCode(ctx context.Context, tenantID, userID pgtype.UUID) (string, error) {
	for range 10 {
		code, err := s.Q.GetReferralCode(ctx, dbgen.GetReferralCodeParams{TenantID: tenantID, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			code, err = s.Q.CreateReferralCode(ctx, dbgen.CreateReferralCodeParams{TenantID: tenantID, UserID: userID, Code: newCode()})
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return code, err
		}
		// Another request made this customer's code, or the new code was taken.
	}
	return "", errors.New("no free referral code found")
}

// RecordReferral remembers who invited a customer who has just registered. It
// reports nothing: a code that does not work must not stop the registration, and
// whoever registers does not learn whether a code exists.
func (s *Service) RecordReferral(ctx context.Context, tenantID, refereeID pgtype.UUID, rawCode string) {
	code := normaliseCode(rawCode)
	if code == "" || !s.Features.Referrals {
		return
	}
	p, _, err := s.program(ctx, tenantID)
	if err == nil && p.Enabled && p.Referral.Enabled {
		_, err = s.Q.CreateReferral(ctx, dbgen.CreateReferralParams{TenantID: tenantID, RefereeID: refereeID, Code: code})
	}
	if err != nil {
		zerolog.Ctx(ctx).Error().Err(err).Msg("referral of a new customer not recorded")
	}
}

// settleReferrals decides the pending referrals whose new customer has an order
// that counts. The reward waits until the order is HoldDays old instead of being
// taken back later: until then a refund or an open return keeps it from counting,
// and a later order can take its place.
func (s *Service) settleReferrals(ctx context.Context, tenantID pgtype.UUID, p Program) (rewarded, rejected int, err error) {
	due, err := s.Q.ListReferralsToSettle(ctx, referralsDue(tenantID, pgtype.UUID{}, p))
	if err != nil {
		return 0, 0, fmt.Errorf("list referrals: %w", err)
	}
	var failed error
	for _, referral := range due {
		if ctx.Err() != nil {
			return rewarded, rejected, errors.Join(failed, ctx.Err())
		}
		outcome, err := s.settleReferral(ctx, tenantID, referral.ID, referral.ReferrerID, p)
		switch {
		case err != nil:
			failed = errors.Join(failed, fmt.Errorf("settle referral %s: %w", referral.ID.String(), err))
		case outcome == outcomeRewarded:
			rewarded++
		case outcome != "":
			rejected++
		}
		if err == nil && outcome != "" {
			obs.IncLoyaltyReferral(outcome)
		}
	}
	return rewarded, rejected, failed
}

func referralsDue(tenantID, id pgtype.UUID, p Program) dbgen.ListReferralsToSettleParams {
	return dbgen.ListReferralsToSettleParams{
		TenantID: tenantID, ID: id, HoldDays: int32(p.Referral.HoldDays), MinAmount: p.Referral.MinOrderAmount, LimitValue: batchSize,
	}
}

// settleReferral decides one referral under the lock of the referrer's profile, so
// two referrals of one customer never pass the limit together. It returns "" when
// there is nothing to decide any more.
func (s *Service) settleReferral(ctx context.Context, tenantID, id, referrerID pgtype.UUID, p Program) (string, error) {
	outcome := ""
	err := s.withAccount(ctx, referrerID, func(a *account) error {
		if _, err := a.q.LockPendingReferral(ctx, dbgen.LockPendingReferralParams{ID: id, TenantID: tenantID}); err != nil {
			return ignoreMissing(err)
		}
		due, err := a.q.ListReferralsToSettle(ctx, referralsDue(tenantID, id, p))
		if err != nil || len(due) == 0 {
			return err // refunded or deleted since the list was read
		}
		if outcome, err = a.judge(ctx, tenantID, due[0], p); err != nil {
			return err
		}
		settled := dbgen.SettleReferralParams{ID: id, TenantID: tenantID, OrderID: due[0].OrderID, Status: "rewarded"}
		if outcome != outcomeRewarded {
			settled.Status, settled.Reason = "rejected", pgtype.Text{String: outcome, Valid: true}
			return a.q.SettleReferral(ctx, settled)
		}
		if err := a.q.SettleReferral(ctx, settled); err != nil {
			return err
		}
		return a.reward(ctx, tenantID, id, p)
	})
	if err != nil {
		return "", err
	}
	return outcome, nil
}

func (a *account) reward(ctx context.Context, tenantID, referralID pgtype.UUID, p Program) error {
	points := min(int32(p.Referral.RewardPoints), math.MaxInt32-a.points)
	if points == 0 {
		return nil
	}
	if err := a.move(ctx, points, "bonus", "Bonus mengajak teman", referralID, "referral"); err != nil {
		return err
	}
	// The balance may still owe points of a refunded order.
	if err := a.settle(ctx); err != nil {
		return err
	}
	if err := a.save(ctx, p); err != nil {
		return err
	}
	return a.notify(ctx, tenantID, NotifyReferralReward, "Bonus mengajak teman",
		fmt.Sprintf("Teman yang Anda ajak sudah berbelanja. Anda mendapat %d poin.", points), map[string]any{"points": points})
}

// judge looks for signs that the referrer and the new customer are one person, that
// the new customer was rewarded for already under another address, and for the limit.
func (a *account) judge(ctx context.Context, tenantID pgtype.UUID, referral dbgen.ListReferralsToSettleRow, p Program) (string, error) {
	referrer, err := a.person(ctx, tenantID, referral.ReferrerID)
	if err != nil {
		return "", err
	}
	referee, err := a.person(ctx, tenantID, referral.RefereeID)
	if err != nil {
		return "", err
	}
	known, err := a.q.ListRewardedReferees(ctx, dbgen.ListRewardedRefereesParams{TenantID: tenantID, ReferrerID: referral.ReferrerID})
	if err != nil {
		return "", fmt.Errorf("list rewarded referrals: %w", err)
	}
	shipsTo := referee.shipsTo[referral.OrderID]
	switch {
	case referrer.email == referee.email:
		return outcomeSameEmail, nil
	case overlap(referrer.phones, referee.phones):
		return outcomeSamePhone, nil
	case slices.ContainsFunc(referrer.addresses, shipsTo.same):
		return outcomeSameAddress, nil
	}
	for _, other := range known {
		if common.Inbox(other.Email) == referee.email || referee.phones[normalisePhone(other.Phone)] || referee.phones[normalisePhone(other.OrderPhone)] {
			return outcomeKnownPerson, nil
		}
	}
	// Counted after the lock, in a statement of its own: it sees every reward given
	// before the lock was free.
	counts, err := a.q.CountReferrals(ctx, dbgen.CountReferralsParams{TenantID: tenantID, ReferrerID: referral.ReferrerID})
	if err != nil {
		return "", fmt.Errorf("count referrals: %w", err)
	}
	if counts.Rewarded >= p.Referral.Limit {
		return outcomeLimitReached, nil
	}
	return outcomeRewarded, nil
}
