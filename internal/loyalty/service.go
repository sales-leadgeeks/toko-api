package loyalty

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

const redemptionKeyConstraint = "uq_loyalty_transactions_user_idempotency_key"

type Service struct {
	Q *dbgen.Queries
}

// Profile is the API shape of a loyalty profile. The next tier is left out for a
// customer who is already in the highest one.
type Profile struct {
	UserID            pgtype.UUID        `json:"user_id"`
	Points            int32              `json:"points"`
	Tier              string             `json:"tier"`
	TierProgress      int32              `json:"tier_progress"`
	LifetimePoints    int32              `json:"lifetime_points"`
	JoinedAt          pgtype.Timestamptz `json:"joined_at"`
	NextTierThreshold int32              `json:"next_tier_threshold,omitempty"`
	NextTierName      string             `json:"next_tier_name,omitempty"`
}

// Transaction is the API shape of a ledger row.
type Transaction = dbgen.GetLoyaltyTransactionsRow

// Redemption is the outcome of a redeemed reward.
type Redemption struct {
	Transaction Transaction
	// Replayed is set when an earlier request with the same key redeemed it.
	Replayed bool
}

// GetProfile returns pgx.ErrNoRows when the customer has no profile.
func (s *Service) GetProfile(ctx context.Context, userID pgtype.UUID) (Profile, error) {
	row, err := s.Q.GetLoyaltyProfile(ctx, userID)
	return Profile(row), err
}

func (s *Service) CreateOrUpdateProfile(ctx context.Context, userID pgtype.UUID, points, tierProgress, lifetimePoints int32, tier string) (dbgen.CreateOrUpdateLoyaltyProfileRow, error) {
	return s.Q.CreateOrUpdateLoyaltyProfile(ctx, dbgen.CreateOrUpdateLoyaltyProfileParams{
		UserID:         userID,
		Points:         points,
		Tier:           tier,
		TierProgress:   tierProgress,
		LifetimePoints: lifetimePoints,
	})
}

// GetTransactions returns one page of the ledger, newest first, and the number of
// rows on all pages. An empty kind means every type.
func (s *Service) GetTransactions(ctx context.Context, userID pgtype.UUID, kind string, page, limit int32) ([]Transaction, int64, error) {
	filter := pgtype.Text{String: kind, Valid: kind != ""}
	total, err := s.Q.GetLoyaltyTransactionCount(ctx, dbgen.GetLoyaltyTransactionCountParams{UserID: userID, Type: filter})
	if err != nil {
		return nil, 0, fmt.Errorf("count loyalty transactions: %w", err)
	}
	rows, err := s.Q.GetLoyaltyTransactions(ctx, dbgen.GetLoyaltyTransactionsParams{
		UserID: userID, Type: filter, LimitValue: limit, OffsetValue: (page - 1) * limit,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("list loyalty transactions: %w", err)
	}
	return rows, total, nil
}

// Redeem spends the points of an active reward, named by id or name. The balance
// check, the deduction and the ledger row are one statement, so concurrent
// redemptions can never spend a point twice. With a key, repeating the request
// returns the first redemption and spends nothing.
func (s *Service) Redeem(ctx context.Context, userID pgtype.UUID, rewardRef, key string) (Redemption, error) {
	if err := common.ValidateIdempotencyKey(key); err != nil {
		return Redemption{}, err
	}
	fingerprint := common.Fingerprint(rewardRef)
	if done, found, err := s.findRedemption(ctx, userID, key, fingerprint); err != nil || found {
		return done, err
	}
	reward, err := s.activeReward(ctx, rewardRef)
	if err != nil {
		return Redemption{}, err
	}
	row, err := s.Q.RedeemLoyaltyPoints(ctx, dbgen.RedeemLoyaltyPointsParams{
		UserID:                 userID,
		Cost:                   reward.PointsCost,
		Description:            "Redeemed reward: " + rewardRef,
		IdempotencyKey:         pgtype.Text{String: key, Valid: key != ""},
		IdempotencyFingerprint: pgtype.Text{String: fingerprint, Valid: key != ""},
	})
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return Redemption{Transaction: Transaction(row)}, nil
	case errors.Is(err, pgx.ErrNoRows):
		// Another request with this key may have spent the points first.
		if done, found, err := s.findRedemption(ctx, userID, key, fingerprint); err != nil || found {
			return done, err
		}
		return Redemption{}, s.insufficientPoints(ctx, userID, reward.PointsCost)
	case errors.As(err, &pgErr) && pgErr.ConstraintName == redemptionKeyConstraint:
		done, found, findErr := s.findRedemption(ctx, userID, key, fingerprint)
		if findErr != nil || found {
			return done, findErr
		}
	}
	return Redemption{}, fmt.Errorf("redeem loyalty points: %w", err)
}

func (s *Service) findRedemption(ctx context.Context, userID pgtype.UUID, key, fingerprint string) (Redemption, bool, error) {
	if key == "" {
		return Redemption{}, false, nil
	}
	row, err := s.Q.GetLoyaltyRedemptionByKey(ctx, dbgen.GetLoyaltyRedemptionByKeyParams{UserID: userID, IdempotencyKey: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return Redemption{}, false, nil
	}
	if err != nil {
		return Redemption{}, false, fmt.Errorf("find loyalty redemption: %w", err)
	}
	if row.IdempotencyFingerprint != fingerprint {
		return Redemption{}, false, common.ErrIdempotencyKeyReused()
	}
	return Redemption{Replayed: true, Transaction: Transaction{
		ID: row.ID, UserID: row.UserID, Type: row.Type, Points: row.Points, Balance: row.Balance, Description: row.Description,
		ReferenceID: row.ReferenceID, ReferenceType: row.ReferenceType, CreatedAt: row.CreatedAt,
	}}, true, nil
}

func (s *Service) activeReward(ctx context.Context, ref string) (dbgen.LoyaltyReward, error) {
	rewards, err := s.Q.GetActiveRewards(ctx)
	if err != nil {
		return dbgen.LoyaltyReward{}, fmt.Errorf("list loyalty rewards: %w", err)
	}
	for _, reward := range rewards {
		if (reward.ID.String() == ref || reward.Name == ref) && reward.PointsCost >= 0 {
			return reward, nil
		}
	}
	return dbgen.LoyaltyReward{}, common.NewAppError("INVALID_REWARD", "reward not found or inactive", http.StatusBadRequest, nil)
}

func (s *Service) insufficientPoints(ctx context.Context, userID pgtype.UUID, cost int32) error {
	profile, err := s.Q.GetLoyaltyProfile(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return common.NewAppError("NOT_FOUND", "loyalty profile not found", http.StatusNotFound, nil)
	}
	if err != nil {
		return fmt.Errorf("load loyalty profile: %w", err)
	}
	return &common.AppError{
		HTTPStatus: http.StatusBadRequest,
		Code:       "INSUFFICIENT_POINTS",
		Message:    "not enough points",
		Details:    map[string]any{"required": cost, "available": profile.Points},
	}
}

func (s *Service) GetActiveRewards(ctx context.Context) ([]dbgen.LoyaltyReward, error) {
	return s.Q.GetActiveRewards(ctx)
}

func (s *Service) UpdateProfilePoints(ctx context.Context, userID pgtype.UUID, points, lifetimePoints int32) (dbgen.UpdateLoyaltyProfilePointsRow, error) {
	return s.Q.UpdateLoyaltyProfilePoints(ctx, dbgen.UpdateLoyaltyProfilePointsParams{
		UserID:         userID,
		Points:         points,
		LifetimePoints: lifetimePoints,
	})
}
