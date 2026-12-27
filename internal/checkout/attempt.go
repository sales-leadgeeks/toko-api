package checkout

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/obs"
)

const (
	maxIdempotencyKeyLen = 200

	idempotencyConstraint = "uq_orders_tenant_user_idempotency_key"
	orderNumberConstraint = "idx_orders_order_number_unique"

	// maxOrderNumberAttempts bounds retries when an order number is taken, which
	// can only happen while a release that numbers orders differently still runs.
	maxOrderNumberAttempts = 5
)

// validateIdempotencyKey accepts an empty key or up to 200 printable ASCII
// characters.
func validateIdempotencyKey(key string) error {
	valid := len(key) <= maxIdempotencyKeyLen
	for i := 0; valid && i < len(key); i++ {
		valid = key[i] > ' ' && key[i] <= '~'
	}
	if valid {
		return nil
	}
	return &common.AppError{
		HTTPStatus: http.StatusBadRequest,
		Code:       "IDEMPOTENCY_KEY_INVALID",
		Message:    fmt.Sprintf("Idempotency-Key must be at most %d printable ASCII characters", maxIdempotencyKeyLen),
	}
}

func errIdempotencyKeyRequired() error {
	return &common.AppError{
		HTTPStatus: http.StatusBadRequest,
		Code:       "IDEMPOTENCY_KEY_REQUIRED",
		Message:    "Idempotency-Key header is required",
	}
}

func errIdempotencyKeyReused() error {
	return &common.AppError{
		HTTPStatus: http.StatusUnprocessableEntity,
		Code:       "IDEMPOTENCY_KEY_REUSED",
		Message:    "Idempotency-Key was already used with a different request",
	}
}

// errAlreadyOrdered ends the checkout transaction when the attempt's order turns
// out to exist already.
type errAlreadyOrdered struct{ order dbgen.Order }

func (errAlreadyOrdered) Error() string { return "checkout attempt already created an order" }

// attempt identifies one checkout attempt of a customer.
type attempt struct {
	tenantID, userID pgtype.UUID
	key              string
	fingerprint      string
}

// newAttempt fingerprints every field of the request that shapes the order. The
// ids are the parsed ones, so their spelling does not matter.
func newAttempt(tenantID, userID, cartID, addressID pgtype.UUID, in Input) attempt {
	payload, _ := json.Marshal([]any{
		cart.UUIDString(cartID), cart.UUIDString(addressID), strings.TrimSpace(in.ShippingService),
		in.ShippingCost, in.PaymentMethod, in.Notes,
	})
	sum := sha256.Sum256(payload)
	return attempt{tenantID: tenantID, userID: userID, key: in.IdempotencyKey, fingerprint: hex.EncodeToString(sum[:])}
}

// find returns the order this attempt already created. The second result is false
// when there is none, or when the attempt has no key.
func (a attempt) find(ctx context.Context, q *dbgen.Queries) (dbgen.Order, bool, error) {
	if a.key == "" {
		return dbgen.Order{}, false, nil
	}
	order, err := q.GetOrderByIdempotencyKey(ctx, dbgen.GetOrderByIdempotencyKeyParams{
		TenantID: a.tenantID, UserID: a.userID, IdempotencyKey: a.key,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.Order{}, false, nil
	}
	if err != nil {
		return dbgen.Order{}, false, fmt.Errorf("find checkout attempt: %w", err)
	}
	if order.IdempotencyFingerprint.String != a.fingerprint {
		return dbgen.Order{}, false, errIdempotencyKeyReused()
	}
	return order, true, nil
}

// columns are the order's idempotency columns, NULL without a key.
func (a attempt) columns() (key, fingerprint pgtype.Text) {
	valid := a.key != ""
	return pgtype.Text{String: a.key, Valid: valid}, pgtype.Text{String: a.fingerprint, Valid: valid}
}

// replay answers a repeated attempt with its order as it is now. An order that
// still waits for payment gets its live payment intent, or a new one when the
// first attempt ended before creating it.
func (s *Service) replay(ctx context.Context, order dbgen.Order, in Input) Output {
	obs.IncCheckoutReplayed()
	out := s.output(order, in.PaymentMethod)
	out.Replayed = true
	if order.Status == dbgen.OrderStatusPENDINGPAYMENT {
		if s.PaymentSvc != nil {
			attachPaymentIntent(ctx, s.PaymentSvc, s.Logger, &out, order.PricingTotal, in.PaymentMethod)
		}
		return out
	}
	if pay, err := s.Q.GetLatestPaymentByOrder(ctx, order.ID); err == nil {
		out.setPayment(pay)
	}
	return out
}

func (s *Service) output(order dbgen.Order, paymentMethod string) Output {
	return Output{
		OrderID:       cart.UUIDString(order.ID),
		OrderNumber:   order.OrderNumber.String,
		Status:        strings.ToLower(string(order.Status)),
		Total:         order.PricingTotal,
		Currency:      order.Currency,
		PaymentMethod: paymentMethod,
		CreatedAt:     order.CreatedAt.Time,
	}
}

// nextOrderNumber gives out the next number of the UTC day (ORD-YYYYMMDD-NNN). It
// runs outside the checkout transaction, so checkouts never wait for each other's
// commit; a checkout that fails afterwards leaves a gap in the sequence.
func nextOrderNumber(ctx context.Context, q *dbgen.Queries, now time.Time) (string, error) {
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	day := pgtype.Date{Time: start, Valid: true}
	number, err := q.NextOrderNumber(ctx, day)
	if errors.Is(err, pgx.ErrNoRows) {
		number, err = q.StartOrderNumbers(ctx, dbgen.StartOrderNumbersParams{
			Day:     day,
			StartAt: pgtype.Timestamptz{Time: start, Valid: true},
			EndAt:   pgtype.Timestamptz{Time: start.Add(24 * time.Hour), Valid: true},
		})
	}
	if err != nil {
		return "", fmt.Errorf("next order number: %w", err)
	}
	return formatOrderNumber(start, number-1), nil
}

// violates reports whether err is a unique violation of the named constraint.
func violates(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}
