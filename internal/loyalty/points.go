package loyalty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/obs"
)

// Points are given and taken back by one worker job that compares the orders with
// loyalty_order_points, not by the code that changes an order. An order becomes
// DELIVERED through staff, bulk changes, courier callbacks and the tracking job,
// and not all of them emit an event; a refund is settled in yet another place. The
// job sees the result of all of them, also after a crash or a pause, and the rows
// make every step happen once.

// Notification types.
const (
	NotifyPointsEarned   = "loyalty_points_earned"
	NotifyReferralReward = "loyalty_referral_reward"
)

// batchSize bounds one step of one store in a run. The next run takes the rest.
const batchSize = 1_000

// Counts summarises a run.
type Counts struct{ OrdersCredited, CustomersSettled, ReferralsRewarded, ReferralsRejected int }

// Run brings the points of every store up to date. One customer or store that
// fails does not stop the others.
func (s *Service) Run(ctx context.Context) (Counts, error) {
	var out Counts
	if !s.Features.LoyaltyProgram {
		return out, nil
	}
	rows, err := s.Q.ListLoyaltyPrograms(ctx)
	if err != nil {
		return out, fmt.Errorf("list loyalty programs: %w", err)
	}
	var failed error
	fail := func(row dbgen.LoyaltyProgram, err error) {
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("store %s: %w", row.TenantID.String(), err))
		}
	}
	programs := make([]Program, len(rows))
	// Refunds come first, in all stores: they lower the tier the next points are
	// multiplied with. They count in stores that switched the program off too.
	for i, row := range rows {
		if programs[i], err = parseProgram(row.Enabled, row.Config, row.UpdatedAt); err != nil {
			fail(row, err)
			continue
		}
		settled, err := s.takeBackRefunded(ctx, row.TenantID, programs[i])
		out.CustomersSettled += settled
		fail(row, err)
	}
	for i, row := range rows {
		if !programs[i].Enabled {
			continue
		}
		if allowed, err := s.mayRunProgram(ctx, row.TenantID); err != nil || !allowed {
			fail(row, err)
			continue
		}
		credited, err := s.creditOrders(ctx, row.TenantID, programs[i])
		out.OrdersCredited += credited
		fail(row, err)
		if s.Features.Referrals && programs[i].Referral.Enabled {
			rewarded, rejected, err := s.settleReferrals(ctx, row.TenantID, programs[i])
			out.ReferralsRewarded += rewarded
			out.ReferralsRejected += rejected
			fail(row, err)
		}
	}
	return out, failed
}

func (s *Service) creditOrders(ctx context.Context, tenantID pgtype.UUID, p Program) (int, error) {
	orders, err := s.Q.ListDeliveredOrdersWithoutPoints(ctx, dbgen.ListDeliveredOrdersWithoutPointsParams{
		TenantID: tenantID, Since: pgtype.Timestamptz{Time: p.EnabledAt, Valid: true}, LimitValue: batchSize,
	})
	if err != nil {
		return 0, fmt.Errorf("list delivered orders: %w", err)
	}
	credited := 0
	var failed error
	for _, order := range orders {
		if ctx.Err() != nil {
			return credited, errors.Join(failed, ctx.Err())
		}
		done, err := s.creditOrder(ctx, tenantID, order.ID, order.UserID, p)
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("credit order %s: %w", order.ID.String(), err))
		}
		if done {
			credited++
		}
	}
	return credited, failed
}

// creditOrder gives the points of one delivered order, at most once. It reports
// whether this call gave them.
func (s *Service) creditOrder(ctx context.Context, tenantID, orderID, userID pgtype.UUID, p Program) (bool, error) {
	credited := false
	err := s.withAccount(ctx, userID, func(a *account) error {
		order, err := a.q.GetDeliveredOrderGoods(ctx, dbgen.GetDeliveredOrderGoodsParams{OrderID: orderID, TenantID: tenantID, UserID: userID})
		if err != nil {
			return ignoreMissing(err) // the account was deleted meanwhile
		}
		earned := min(p.points(order.Goods, a.lifetime), math.MaxInt32-max(a.points, a.lifetime))
		inserted, err := a.q.InsertLoyaltyOrderPoints(ctx, dbgen.InsertLoyaltyOrderPointsParams{OrderID: orderID, TenantID: tenantID, UserID: userID, Earned: earned})
		if err != nil || inserted == 0 {
			return err
		}
		credited = true
		if earned == 0 {
			return nil
		}
		before := a.points
		if err := a.move(ctx, earned, "earned", "Poin dari pesanan "+order.OrderNumber, orderID, "order"); err != nil {
			return err
		}
		a.lifetime += earned
		// The order may have been refunded already, and an earlier one may still owe.
		if err := a.settle(ctx); err != nil {
			return err
		}
		if err := a.save(ctx, p); err != nil {
			return err
		}
		if a.points <= before {
			return nil
		}
		return a.notify(ctx, tenantID, NotifyPointsEarned, "Poin bertambah",
			fmt.Sprintf("Anda mendapat %d poin dari pesanan %s.", a.points-before, order.OrderNumber),
			map[string]any{"orderId": orderID.String(), "points": a.points - before})
	})
	return credited && err == nil, err
}

func (s *Service) takeBackRefunded(ctx context.Context, tenantID pgtype.UUID, p Program) (int, error) {
	customers, err := s.Q.ListCustomersWithRefundedPoints(ctx, dbgen.ListCustomersWithRefundedPointsParams{TenantID: tenantID, LimitValue: batchSize})
	if err != nil {
		return 0, fmt.Errorf("list refunded orders: %w", err)
	}
	settled := 0
	var failed error
	for _, userID := range customers {
		if ctx.Err() != nil {
			return settled, errors.Join(failed, ctx.Err())
		}
		if err := s.settleCustomer(ctx, userID, p); err != nil {
			failed = errors.Join(failed, fmt.Errorf("take back points of customer %s: %w", userID.String(), err))
			continue
		}
		settled++
	}
	return settled, failed
}

func (s *Service) settleCustomer(ctx context.Context, userID pgtype.UUID, p Program) error {
	return s.withAccount(ctx, userID, func(a *account) error {
		if err := a.settle(ctx); err != nil {
			return err
		}
		return a.save(ctx, p)
	})
}

// settleBeforeSpending takes back the points of refunds the job has not seen yet,
// so that they cannot be spent first.
func (s *Service) settleBeforeSpending(ctx context.Context, userID pgtype.UUID) error {
	if !s.Features.LoyaltyProgram {
		return nil
	}
	orders, err := s.Q.ListLoyaltyOrdersToSettle(ctx, userID)
	if err != nil {
		return fmt.Errorf("list refunded orders: %w", err)
	}
	for _, order := range orders {
		if order.Lost > order.Reversed {
			p, _, err := s.program(ctx, order.TenantID)
			if err != nil {
				return err
			}
			return s.settleCustomer(ctx, userID, p)
		}
	}
	return nil
}

// account is the balance of one customer while its row is locked.
type account struct {
	q      *dbgen.Queries
	userID pgtype.UUID
	points int32
	// lifetime decides the tier. Points of orders raise it, refunds lower it;
	// spending points and referral rewards leave it alone.
	lifetime int32
	// moved are the points by ledger type, counted once the transaction is committed.
	moved map[string]int
}

// withAccount locks the profile of a customer, creating it when there is none, and
// runs fn in that transaction. Nothing happens for a deleted account.
func (s *Service) withAccount(ctx context.Context, userID pgtype.UUID, fn func(*account) error) error {
	a := account{userID: userID, moved: map[string]int{}}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		a.q = s.Q.WithTx(tx)
		if _, err := a.q.LockLoyaltyCustomer(ctx, userID); err != nil {
			return ignoreMissing(err)
		}
		if err := a.q.EnsureLoyaltyProfile(ctx, userID); err != nil {
			return fmt.Errorf("create loyalty profile: %w", err)
		}
		row, err := a.q.LockLoyaltyProfile(ctx, userID)
		if err != nil {
			return fmt.Errorf("lock loyalty profile: %w", err)
		}
		a.points, a.lifetime = row.Points, row.LifetimePoints
		return fn(&a)
	})
	if err == nil {
		for kind, points := range a.moved {
			obs.AddLoyaltyPoints(kind, points)
		}
	}
	return err
}

// move changes the balance and writes the ledger row.
func (a *account) move(ctx context.Context, points int32, kind, description string, reference pgtype.UUID, referenceType string) error {
	balance, err := a.q.MoveLoyaltyPoints(ctx, dbgen.MoveLoyaltyPointsParams{
		UserID: a.userID, Points: points, Type: kind, Description: description,
		ReferenceID: reference, ReferenceType: pgtype.Text{String: referenceType, Valid: true},
	})
	if err != nil {
		return fmt.Errorf("write loyalty points: %w", err)
	}
	a.points = balance
	a.moved[kind] += int(max(points, -points))
	return nil
}

// settle takes back the points of refunded goods. The lifetime points fall at
// once. The balance pays what it can: it never goes below zero, and what is
// missing is taken from the next points the customer gets.
func (a *account) settle(ctx context.Context) error {
	orders, err := a.q.ListLoyaltyOrdersToSettle(ctx, a.userID)
	if err != nil {
		return fmt.Errorf("list refunded orders: %w", err)
	}
	for _, order := range orders {
		if order.Lost > order.Reversed {
			if err := a.q.SetLoyaltyOrderReversed(ctx, dbgen.SetLoyaltyOrderReversedParams{
				OrderID: order.OrderID, TenantID: order.TenantID, UserID: a.userID, Reversed: order.Lost,
			}); err != nil {
				return fmt.Errorf("reverse order points: %w", err)
			}
			a.lifetime = max(a.lifetime-(order.Lost-order.Reversed), 0)
		}
		if take := min(a.points, order.Lost-order.Taken); take > 0 {
			if err := a.move(ctx, -take, "adjusted", "Poin ditarik karena pengembalian dana pesanan "+order.OrderNumber, order.OrderID, "order"); err != nil {
				return err
			}
		}
	}
	return nil
}

// save stores the lifetime points and the tier they give in the store of p. The
// profile endpoint works the tier out again for the store that asks; the stored one
// is for the data export and for the time the program is off.
func (a *account) save(ctx context.Context, p Program) error {
	st := p.standing(a.lifetime)
	if err := a.q.SaveLoyaltyStanding(ctx, dbgen.SaveLoyaltyStandingParams{
		UserID: a.userID, LifetimePoints: a.lifetime, Tier: st.tier, TierProgress: st.progress,
		NextTierThreshold: pgtype.Int4{Int32: st.nextThreshold, Valid: st.nextTier != ""},
		NextTierName:      pgtype.Text{String: st.nextTier, Valid: st.nextTier != ""},
	}); err != nil {
		return fmt.Errorf("save loyalty standing: %w", err)
	}
	return nil
}

func (a *account) notify(ctx context.Context, tenantID pgtype.UUID, kind, title, body string, data map[string]any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if _, err := a.q.CreateNotification(ctx, dbgen.CreateNotificationParams{
		UserID: a.userID, TenantID: tenantID, Type: kind, Title: title, Body: body, Data: raw,
	}); err != nil {
		return fmt.Errorf("notify customer: %w", err)
	}
	return nil
}

func ignoreMissing(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}
