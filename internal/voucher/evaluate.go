package voucher

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// API error codes for a voucher that cannot be applied to an order.
const (
	CodeInvalid       = "VOUCHER_INVALID"
	CodeNotApplicable = "VOUCHER_NOT_APPLICABLE"
	CodeUsageExceeded = "VOUCHER_USAGE_EXCEEDED"
)

// Reason says why a voucher was refused. The values are part of the API
// contract (details.reason).
type Reason string

const (
	ReasonNotFound        Reason = "NOT_FOUND"
	ReasonNotStarted      Reason = "NOT_STARTED"
	ReasonExpired         Reason = "EXPIRED"
	ReasonMinSpend        Reason = "MIN_SPEND"
	ReasonNoEligibleItems Reason = "NO_ELIGIBLE_ITEMS"
	ReasonUsageLimit      Reason = "USAGE_LIMIT"
	ReasonPerUserLimit    Reason = "PER_USER_LIMIT"
)

// Rejection is the error for a voucher that exists or not, but does not give a
// discount here. It unwraps to the matching Err* value of this package.
type Rejection struct {
	VoucherCode string
	Reason      Reason
	// MinSpend is set for ReasonMinSpend.
	MinSpend int64
	err      error
}

func reject(code string, reason Reason, err error) *Rejection {
	return &Rejection{VoucherCode: code, Reason: reason, err: err}
}

func (r *Rejection) Error() string { return r.err.Error() }

func (r *Rejection) Unwrap() error { return r.err }

// Code is the API error code of the rejection.
func (r *Rejection) Code() string {
	switch r.Reason {
	case ReasonNotFound:
		return CodeInvalid
	case ReasonUsageLimit, ReasonPerUserLimit:
		return CodeUsageExceeded
	default:
		return CodeNotApplicable
	}
}

// Message tells the shopper why the voucher gives nothing.
func (r *Rejection) Message() string {
	switch r.Reason {
	case ReasonNotFound:
		return "voucher tidak ditemukan"
	case ReasonNotStarted:
		return "voucher belum berlaku"
	case ReasonExpired:
		return "voucher sudah berakhir"
	case ReasonUsageLimit:
		return "kuota voucher sudah habis"
	case ReasonNoEligibleItems:
		return "voucher tidak berlaku untuk produk di keranjang"
	case ReasonMinSpend:
		return "belum memenuhi minimum belanja voucher"
	case ReasonPerUserLimit:
		return "voucher sudah pernah digunakan"
	}
	return "voucher tidak valid"
}

// AppError is the checkout answer for the rejection: 400 for an unknown code,
// 409 for a voucher that does not fit this order.
func (r *Rejection) AppError() *common.AppError {
	status, advice := http.StatusConflict, "; hapus kode voucher untuk melanjutkan"
	details := map[string]any{"voucherCode": r.VoucherCode}
	switch r.Reason {
	case ReasonNotFound:
		status = http.StatusBadRequest
	case ReasonMinSpend, ReasonNoEligibleItems:
		advice = "; tambah barang atau hapus kode voucher"
	}
	if r.Reason != ReasonNotFound {
		details["reason"] = string(r.Reason)
	}
	if r.Reason == ReasonMinSpend {
		details["minSpend"] = r.MinSpend
	}
	return &common.AppError{HTTPStatus: status, Code: r.Code(), Message: r.Message() + advice, Details: details}
}

// Line is one priced cart line.
type Line struct {
	ProductID pgtype.UUID
	Subtotal  int64
}

// EvaluateQueries is the slice of the generated queries Evaluate needs. Bind it
// to a transaction to evaluate on the rows that transaction sees.
type EvaluateQueries interface {
	GetVoucherByCode(ctx context.Context, arg dbgen.GetVoucherByCodeParams) (dbgen.Voucher, error)
	GetVoucherByCodeForUpdate(ctx context.Context, arg dbgen.GetVoucherByCodeForUpdateParams) (dbgen.Voucher, error)
	CountVoucherUsageByUser(ctx context.Context, arg dbgen.CountVoucherUsageByUserParams) (int64, error)
	ListProductScopes(ctx context.Context, arg dbgen.ListProductScopesParams) ([]dbgen.ListProductScopesRow, error)
}

var _ EvaluateQueries = (*dbgen.Queries)(nil)

// EvaluateInput describes the lines a voucher is applied to.
type EvaluateInput struct {
	TenantID pgtype.UUID
	Code     string
	// UserID is the customer whose per-user limit applies; a guest cart leaves it
	// invalid and the limit is checked at checkout.
	UserID pgtype.UUID
	Lines  []Line
	// Lock takes the voucher's row lock, so its counters cannot change until the
	// caller's transaction ends. Vouchers are last in the lock order.
	Lock bool
}

// Evaluation is an applicable voucher and its discount.
type Evaluation struct {
	Voucher  dbgen.Voucher
	Discount int64
	Eligible int64
}

// Evaluate is the single rule for "does this voucher apply, and for how much".
// The cart, the checkout draft, the checkout and the admin preview all use it.
// A voucher that does not apply is a *Rejection; any other error is a failure.
//
// Codes are unique per tenant and resolved within in.TenantID only, so another
// tenant's voucher reads exactly like an unknown code.
func Evaluate(ctx context.Context, q EvaluateQueries, now time.Time, defaultPerUserLimit int, in EvaluateInput) (Evaluation, error) {
	code := strings.TrimSpace(in.Code)
	voucher, err := loadVoucher(ctx, q, in.TenantID, code, in.Lock)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Evaluation{}, reject(code, ReasonNotFound, ErrNotEligible)
		}
		return Evaluation{}, fmt.Errorf("load voucher: %w", err)
	}
	rule := RuleFromModel(voucher)
	rule.DefaultLimit = defaultPerUserLimit

	var items []Item
	var subtotal int64
	for _, line := range in.Lines {
		subtotal += line.Subtotal
		item := Item{Subtotal: line.Subtotal}
		if line.ProductID.Valid {
			id := uuid.UUID(line.ProductID.Bytes)
			item.ProductID = &id
		}
		items = append(items, item)
	}
	if len(rule.CategoryIDs) > 0 || len(rule.BrandIDs) > 0 {
		if err := fillScopes(ctx, q, in.TenantID, in.Lines, items); err != nil {
			return Evaluation{}, err
		}
	}
	return evaluateRule(ctx, q, now, voucher, rule, in.UserID, subtotal, items)
}

func loadVoucher(ctx context.Context, q EvaluateQueries, tenantID pgtype.UUID, code string, lock bool) (dbgen.Voucher, error) {
	if code == "" || !tenantID.Valid {
		return dbgen.Voucher{}, pgx.ErrNoRows
	}
	if lock {
		return q.GetVoucherByCodeForUpdate(ctx, dbgen.GetVoucherByCodeForUpdateParams{TenantID: tenantID, Code: code})
	}
	return q.GetVoucherByCode(ctx, dbgen.GetVoucherByCodeParams{TenantID: tenantID, Code: code})
}

// fillScopes adds each line's category and brand to items (same order as lines).
func fillScopes(ctx context.Context, q EvaluateQueries, tenantID pgtype.UUID, lines []Line, items []Item) error {
	ids := make([]pgtype.UUID, 0, len(lines))
	for _, line := range lines {
		if line.ProductID.Valid {
			ids = append(ids, line.ProductID)
		}
	}
	rows, err := q.ListProductScopes(ctx, dbgen.ListProductScopesParams{TenantID: tenantID, ProductIds: ids})
	if err != nil {
		return fmt.Errorf("load product scopes: %w", err)
	}
	scopes := make(map[[16]byte]dbgen.ListProductScopesRow, len(rows))
	for _, row := range rows {
		scopes[row.ID.Bytes] = row
	}
	for i, line := range lines {
		scope, ok := scopes[line.ProductID.Bytes]
		if !ok {
			continue
		}
		if scope.CategoryID.Valid {
			id := uuid.UUID(scope.CategoryID.Bytes)
			items[i].CategoryID = &id
		}
		if scope.BrandID.Valid {
			id := uuid.UUID(scope.BrandID.Bytes)
			items[i].BrandID = &id
		}
	}
	return nil
}

type usageCounter interface {
	CountVoucherUsageByUser(ctx context.Context, arg dbgen.CountVoucherUsageByUserParams) (int64, error)
}

func evaluateRule(ctx context.Context, q usageCounter, now time.Time, voucher dbgen.Voucher, rule Rule, userID pgtype.UUID, subtotal int64, items []Item) (Evaluation, error) {
	rule.EffectiveLimit = effectivePerUserLimit(rule)
	if rule.EffectiveLimit > 0 && userID.Valid {
		used, err := q.CountVoucherUsageByUser(ctx, dbgen.CountVoucherUsageByUserParams{VoucherID: voucher.ID, UserID: userID})
		if err != nil {
			return Evaluation{}, fmt.Errorf("count voucher usage: %w", err)
		}
		rule.PerUserUsed = int32(min(used, int64(1<<31-1)))
	}
	if err := rule.Validate(now, subtotal); err != nil {
		rejection := reject(voucher.Code, reasonOf(err), err)
		if rejection.Reason == ReasonMinSpend {
			rejection.MinSpend = voucher.MinSpend
		}
		return Evaluation{}, rejection
	}
	eligible := EligibleSubtotal(items, rule)
	discount := Compute(eligible, rule)
	if discount <= 0 {
		return Evaluation{}, reject(voucher.Code, ReasonNoEligibleItems, ErrNotEligible)
	}
	return Evaluation{Voucher: voucher, Discount: discount, Eligible: eligible}, nil
}

func reasonOf(err error) Reason {
	switch {
	case errors.Is(err, ErrVoucherInactive):
		return ReasonNotStarted
	case errors.Is(err, ErrVoucherExpired):
		return ReasonExpired
	case errors.Is(err, ErrUsageLimitReached):
		return ReasonUsageLimit
	case errors.Is(err, ErrPerUserLimitReached):
		return ReasonPerUserLimit
	case errors.Is(err, ErrMinimumSpendUnmet):
		return ReasonMinSpend
	default:
		return ReasonNoEligibleItems
	}
}
