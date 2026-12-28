package voucher

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// Querier captures the database methods required by the voucher service.
type Querier interface {
	GetVoucherByCode(ctx context.Context, arg dbgen.GetVoucherByCodeParams) (dbgen.Voucher, error)
	GetVoucherByCodeForUpdate(ctx context.Context, arg dbgen.GetVoucherByCodeForUpdateParams) (dbgen.Voucher, error)
	CountVoucherUsageByUser(ctx context.Context, arg dbgen.CountVoucherUsageByUserParams) (int64, error)
	GetVoucherUsageByOrder(ctx context.Context, arg dbgen.GetVoucherUsageByOrderParams) (dbgen.VoucherUsage, error)
	InsertVoucherUsage(ctx context.Context, arg dbgen.InsertVoucherUsageParams) error
	IncreaseVoucherUsedCount(ctx context.Context, id pgtype.UUID) error
	MarkVoucherUsageUsed(ctx context.Context, arg dbgen.MarkVoucherUsageUsedParams) (int64, error)
}

// PreviewResult describes the outcome of evaluating a voucher without mutating state.
type PreviewResult struct {
	Discount       int64  `json:"discount"`
	EligibleAmount int64  `json:"eligible_amount"`
	Code           string `json:"code"`
}

// Service encapsulates voucher rules evaluation and settlement behaviour.
type Service struct {
	Q                   Querier
	Now                 func() time.Time
	DefaultPerUserLimit int
}

// Preview performs a dry-run evaluation for the given cart context. Voucher
// codes are unique per tenant, so the code is resolved within tenantID only.
func (s *Service) Preview(ctx context.Context, tenantID pgtype.UUID, code string, userID *string, cartTotal int64, items []Item) (PreviewResult, error) {
	if s == nil || s.Q == nil {
		return PreviewResult{}, errors.New("voucher service not configured")
	}
	trimmed := strings.TrimSpace(code)
	if trimmed == "" {
		return PreviewResult{}, fmt.Errorf("code is required: %w", ErrNotEligible)
	}
	if !tenantID.Valid {
		return PreviewResult{}, ErrNotEligible
	}
	voucher, err := s.Q.GetVoucherByCode(ctx, dbgen.GetVoucherByCodeParams{TenantID: tenantID, Code: trimmed})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PreviewResult{}, ErrNotEligible
		}
		return PreviewResult{}, err
	}
	var user pgtype.UUID
	if userID != nil && *userID != "" {
		if user, err = parseUUID(*userID); err != nil {
			return PreviewResult{}, common.ErrBadRequest("userId must be a UUID")
		}
	}
	rule := RuleFromModel(voucher)
	rule.MaxStack = 1
	rule.DefaultLimit = s.DefaultPerUserLimit
	ev, err := evaluateRule(ctx, s.Q, s.now(), voucher, rule, user, cartTotal, items)
	if err != nil {
		return PreviewResult{}, err
	}
	return PreviewResult{Discount: ev.Discount, EligibleAmount: ev.Eligible, Code: voucher.Code}, nil
}

// EvaluateOn applies Evaluate with the service's clock and default per-user
// limit on q, usually the caller's transaction.
func (s *Service) EvaluateOn(ctx context.Context, q EvaluateQueries, in EvaluateInput) (Evaluation, error) {
	if s == nil {
		return Evaluation{}, errors.New("voucher service not configured")
	}
	return Evaluate(ctx, q, s.now(), s.DefaultPerUserLimit, in)
}

// ErrChanged means the voucher no longer gives the discount the order was priced
// with. The caller prices the order again.
var ErrChanged = errors.New("voucher changed while the order was being placed")

// ReserveQueries is the slice of the generated queries ReserveTx needs.
type ReserveQueries interface {
	EvaluateQueries
	ReserveVoucherUsage(ctx context.Context, arg dbgen.ReserveVoucherUsageParams) error
	IncreaseVoucherUsedCount(ctx context.Context, id pgtype.UUID) error
}

// ReserveTx holds one use of the voucher for an unpaid order on q (the caller's
// transaction). It locks the voucher row, evaluates it again and counts the use,
// so concurrent orders can never exceed a limit. priced is the evaluation the
// order was priced with; when the voucher gives another discount now, ReserveTx
// returns ErrChanged. Call it last: vouchers end the lock order.
func (s *Service) ReserveTx(ctx context.Context, q ReserveQueries, in EvaluateInput, priced Evaluation, orderID pgtype.UUID) error {
	in.Lock = true
	current, err := s.EvaluateOn(ctx, q, in)
	if err != nil {
		return err
	}
	if current.Voucher.ID != priced.Voucher.ID || current.Discount != priced.Discount {
		return ErrChanged
	}
	if err := q.ReserveVoucherUsage(ctx, dbgen.ReserveVoucherUsageParams{
		VoucherID: current.Voucher.ID, UserID: in.UserID, OrderID: orderID, Amount: current.Discount,
	}); err != nil {
		return fmt.Errorf("reserve voucher usage: %w", err)
	}
	if err := q.IncreaseVoucherUsedCount(ctx, current.Voucher.ID); err != nil {
		return fmt.Errorf("count reserved voucher: %w", err)
	}
	return nil
}

// SettleQueries is the slice of the generated queries SettleTx needs. Callers
// pass queries bound to their own transaction so the usage row and the
// used_count increment commit or roll back with it. *dbgen.Queries and the
// service's Querier satisfy it.
type SettleQueries interface {
	GetVoucherByCodeForUpdate(ctx context.Context, arg dbgen.GetVoucherByCodeForUpdateParams) (dbgen.Voucher, error)
	GetVoucherUsageByOrder(ctx context.Context, arg dbgen.GetVoucherUsageByOrderParams) (dbgen.VoucherUsage, error)
	InsertVoucherUsage(ctx context.Context, arg dbgen.InsertVoucherUsageParams) error
	IncreaseVoucherUsedCount(ctx context.Context, id pgtype.UUID) error
	MarkVoucherUsageUsed(ctx context.Context, arg dbgen.MarkVoucherUsageUsedParams) (int64, error)
}

var _ SettleQueries = (*dbgen.Queries)(nil)

// Settle records voucher usage at order payment time on the service's own
// queries (no caller transaction). See SettleTx.
func (s *Service) Settle(ctx context.Context, tenantID pgtype.UUID, code string, orderID pgtype.UUID, userID pgtype.UUID, amount int64) error {
	if s == nil || s.Q == nil {
		return errors.New("voucher service not configured")
	}
	return s.SettleTx(ctx, s.Q, tenantID, code, orderID, userID, amount)
}

// SettleTx records voucher usage at order payment time on q (the caller's
// transaction), idempotently per (voucher, order). A usage reserved at checkout
// becomes used without being counted again; without one the use is recorded and
// counted now. The order is already paid, so limits are never checked here.
// Every query error, including the used_count increment's, is returned so the
// caller can roll the whole settlement back.
//
// tenantID is the order's tenant and the code is resolved within it only
// (codes are unique per tenant), so another tenant's voucher with the same code
// is never settled against the order.
func (s *Service) SettleTx(ctx context.Context, q SettleQueries, tenantID pgtype.UUID, code string, orderID pgtype.UUID, userID pgtype.UUID, amount int64) error {
	if s == nil || q == nil {
		return errors.New("voucher service not configured")
	}
	if strings.TrimSpace(code) == "" || !orderID.Valid || amount < 0 {
		return nil
	}
	if !tenantID.Valid {
		zerolog.Ctx(ctx).Warn().
			Str("order_id", uuidText(orderID)).
			Msg("voucher settlement skipped: order has no tenant")
		return nil
	}
	voucher, err := q.GetVoucherByCodeForUpdate(ctx, dbgen.GetVoucherByCodeForUpdateParams{TenantID: tenantID, Code: code})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Unknown in the order's tenant (deleted, or a code that only
			// exists in another tenant): checkout gave no discount for it.
			return nil
		}
		return fmt.Errorf("lock voucher: %w", err)
	}
	usage, err := q.GetVoucherUsageByOrder(ctx, dbgen.GetVoucherUsageByOrderParams{VoucherID: voucher.ID, OrderID: orderID})
	if err == nil {
		return settleExisting(ctx, q, usage)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read voucher usage: %w", err)
	}
	params := dbgen.InsertVoucherUsageParams{VoucherID: voucher.ID, OrderID: orderID, Amount: amount}
	if userID.Valid {
		params.UserID = userID
	}
	if err := q.InsertVoucherUsage(ctx, params); err != nil {
		return fmt.Errorf("insert voucher usage: %w", err)
	}
	if err := q.IncreaseVoucherUsedCount(ctx, voucher.ID); err != nil {
		return fmt.Errorf("increase voucher used count: %w", err)
	}
	return nil
}

// Usage states of voucher_usages.status.
const (
	UsageReserved = "RESERVED"
	UsageUsed     = "USED"
	UsageReleased = "RELEASED"
)

// settleExisting turns an existing usage row into a use. A RESERVED row is
// already in used_count; a RELEASED one was taken out of it and is added back.
func settleExisting(ctx context.Context, q SettleQueries, usage dbgen.VoucherUsage) error {
	if usage.Status != UsageReserved && usage.Status != UsageReleased {
		return nil
	}
	changed, err := q.MarkVoucherUsageUsed(ctx, dbgen.MarkVoucherUsageUsedParams{ID: usage.ID, FromStatus: usage.Status})
	if err != nil {
		return fmt.Errorf("mark voucher usage used: %w", err)
	}
	if changed > 0 && usage.Status == UsageReleased {
		if err := q.IncreaseVoucherUsedCount(ctx, usage.VoucherID); err != nil {
			return fmt.Errorf("increase voucher used count: %w", err)
		}
	}
	return nil
}

func (s *Service) now() time.Time {
	if s != nil && s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// RuleFromModel converts the generated sqlc model into a Rule used for evaluation.
func RuleFromModel(v dbgen.Voucher) Rule {
	rule := Rule{
		Code:         v.Code,
		Kind:         string(v.Kind),
		Value:        v.Value,
		MinSpend:     v.MinSpend,
		UsedCount:    v.UsedCount,
		PerUserLimit: nullableInt32(v.PerUserLimit),
		PercentBps:   nullableInt32(v.PercentBps),
		Combinable:   v.Combinable,
		Priority:     int(v.Priority),
	}
	if v.ValidFrom.Valid {
		rule.ValidFrom = &v.ValidFrom.Time
	}
	if v.ValidTo.Valid {
		rule.ValidTo = &v.ValidTo.Time
	}
	if v.UsageLimit.Valid {
		limit := v.UsageLimit.Int32
		rule.UsageLimit = &limit
	}
	rule.ProductIDs = toUUIDSlice(v.ProductIds)
	rule.CategoryIDs = toUUIDSlice(v.CategoryIds)
	rule.BrandIDs = toUUIDSlice(v.BrandIds)
	return rule
}

// effectivePerUserLimit is the one per-user rule: NULL means the configured
// default, 0 (or less) means unlimited. It returns 0 for "no limit".
func effectivePerUserLimit(rule Rule) int32 {
	limit := int32(rule.DefaultLimit)
	if rule.PerUserLimit != nil {
		limit = *rule.PerUserLimit
	}
	return max(limit, 0)
}

func nullableInt32(v pgtype.Int4) *int32 {
	if v.Valid {
		val := v.Int32
		return &val
	}
	return nil
}

func toUUIDSlice(values []pgtype.UUID) []uuid.UUID {
	if len(values) == 0 {
		return nil
	}
	out := make([]uuid.UUID, 0, len(values))
	for _, v := range values {
		if v.Valid {
			out = append(out, uuid.UUID(v.Bytes))
		}
	}
	return out
}

func parseUUID(value string) (pgtype.UUID, error) {
	parsed, err := uuid.Parse(strings.TrimSpace(value))
	if err != nil {
		return pgtype.UUID{}, err
	}
	return pgtype.UUID{Bytes: parsed, Valid: true}, nil
}

func uuidText(id pgtype.UUID) string {
	if !id.Valid {
		return ""
	}
	return uuid.UUID(id.Bytes).String()
}
