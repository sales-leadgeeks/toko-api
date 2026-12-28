package payment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"

	"github.com/noah-isme/backend-toko/internal/analytics"
	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/db/txretry"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/reservation"
	"github.com/noah-isme/backend-toko/internal/voucher"
)

// Webhook handles payment provider callbacks, including signature verification and settlement.
type Webhook struct {
	Q            *dbgen.Queries
	Pool         *pgxpool.Pool
	Providers    map[string]Provider
	Replay       *redis.Client
	ReplayTTL    time.Duration
	Voucher      VoucherSettler
	Events       *events.Bus
	CatalogCache *catalog.Cache
	Analytics    *analytics.Service
	// Logger is optional; it reports late payments and settlement anomalies.
	Logger *zerolog.Logger
}

// VoucherSettler records voucher usage as part of order settlement, on the
// settlement transaction's queries (q), so a rollback also undoes the usage
// row and the used_count increment. *voucher.Service implements it.
type VoucherSettler interface {
	SettleTx(ctx context.Context, q voucher.SettleQueries, tenantID pgtype.UUID, code string, orderID pgtype.UUID, userID pgtype.UUID, amount int64) error
}

// DuplicateCaptureEvent is the payment_events payload "event" written when a
// PAID callback arrives for an order that another payment already settled. The
// refund-needed queries (internal/db/queries/admin_orders.sql) look for it.
const DuplicateCaptureEvent = "webhook.duplicate_capture"

const codeAmountMismatch = "AMOUNT_MISMATCH"

// Fixed messages for callback failures: the cause is logged, never returned.
const (
	msgWebhookInvalid     = "callback payload could not be verified"
	msgWebhookUnavailable = "callback could not be processed; retry later"
)

// webhookError is a handled failure that maps to an HTTP error response.
type webhookError struct {
	status  int
	code    string
	message string
	details map[string]any
}

func (e *webhookError) Error() string { return e.code + ": " + e.message }

func fail(status int, code, message string) error {
	return &webhookError{status: status, code: code, message: message}
}

// settlementResult describes what one settlement transaction changed. Events
// are emitted from it after commit, and only for real state changes.
type settlementResult struct {
	order           dbgen.Order
	payment         dbgen.Payment
	newStatus       dbgen.PaymentStatus
	paymentChanged  bool
	settled         bool
	late            bool
	orderCanceled   bool
	refundEventOnly bool
	// superseded: a FAILED/EXPIRED callback for a payment the order does not
	// depend on (a newer payment or a transfer proof exists, or the order is
	// paid). The payment changes, but the customer is not notified.
	superseded       bool
	slugs            []string
	notCommittedRows int
	// reversed: the provider took a captured payment back. Staff decide about the order.
	reversed bool
	// events are stored with the change and dispatched after the commit.
	events []dbgen.DomainEvent
}

// statusRecorder captures the response status so the replay key can be
// dropped when the request did not succeed.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the server's writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Handle processes webhook callbacks for the configured payment provider(s).
//
// Race safety: the settlement transaction locks the order row first (see the
// lock order in internal/reservation), so it serialises with the
// checkout-expiry job, customer cancel and admin confirmation. Payment rows
// and events change only on a real state transition, which makes provider
// retries and duplicate callbacks (Midtrans capture + settlement) idempotent.
// A callback that names a payment (Xendit invoice id) changes only that
// payment; the others change the order's latest one.
// A PAID callback for an order that is no longer PENDING_PAYMENT takes the
// late-payment path: the payment is recorded PAID, the order is left alone,
// payment.late is emitted for ops, and the response is 204.
func (h Webhook) Handle(w http.ResponseWriter, r *http.Request) {
	if h.Q == nil || h.Providers == nil {
		common.JSONError(w, http.StatusInternalServerError, "PAYMENT_NOT_CONFIGURED", "webhook unavailable", nil)
		return
	}
	ctx, span := otel.Tracer("payment.Webhook").Start(r.Context(), "PaymentWebhook.Handle")
	defer span.End()
	r = r.WithContext(ctx)

	providerKey := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "provider")))
	providerLabel := normaliseLabel(providerKey)
	outcome := "error"
	defer func() {
		if obs.PaymentWebhookTotal != nil {
			obs.PaymentWebhookTotal.WithLabelValues(providerLabel, outcome).Inc()
		}
	}()
	span.SetAttributes(attribute.String("payment.webhook.provider", providerKey))

	provider, ok := h.Providers[providerKey]
	if !ok {
		span.RecordError(errors.New("unknown provider"))
		providerLabel = "unknown" // not a metric for every name a client invents
		common.JSONError(w, http.StatusNotFound, "PROVIDER_NOT_SUPPORTED", "unknown provider", nil)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		span.RecordError(err)
		common.JSONError(w, http.StatusBadRequest, "INVALID_BODY", "unable to read payload", nil)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	result, err := provider.VerifyWebhook(r, body)
	if err != nil {
		span.RecordError(err)
		h.logger().Warn().Err(err).Str("provider", providerLabel).Msg("payment callback could not be verified")
		common.JSONError(w, http.StatusBadRequest, "WEBHOOK_INVALID", msgWebhookInvalid, nil)
		return
	}
	if !result.Valid {
		span.RecordError(errors.New("invalid signature"))
		h.logger().Warn().Err(result.Err).Str("provider", providerLabel).Msg("payment callback refused")
		common.JSONError(w, http.StatusUnauthorized, "INVALID_SIGNATURE", "signature verification failed", nil)
		return
	}
	rec := &statusRecorder{ResponseWriter: w}
	w = rec
	if h.Replay != nil && h.ReplayTTL > 0 {
		key := fmt.Sprintf("wh:%s:%s", providerKey, common.Sha256Hex(string(body)))
		ok, err := h.Replay.SetNX(r.Context(), key, "1", min(h.ReplayTTL, replayPending)).Result()
		if err != nil {
			span.RecordError(err)
			h.logger().Error().Err(err).Str("provider", providerLabel).Msg("payment callback replay store unavailable")
			common.JSONError(w, http.StatusServiceUnavailable, "REPLAY_STORE_ERROR", msgWebhookUnavailable, nil)
			return
		}
		if !ok {
			span.AddEvent("payment webhook replay prevented")
			common.JSONError(w, http.StatusConflict, "REPLAY", "duplicate webhook", nil)
			return
		}
		// Only a successful delivery is remembered: when this request fails
		// the provider's retry with the same body must be processed.
		defer func() {
			if rec.status < 200 || rec.status >= 300 {
				_ = h.Replay.Del(context.Background(), key).Err()
			} else {
				_ = h.Replay.Expire(context.Background(), key, h.ReplayTTL).Err()
			}
		}()
	}
	if result.ProviderPayload == nil {
		result.ProviderPayload = body
	}
	orderUUID, err := cart.ToUUID(result.OrderID)
	if err != nil {
		span.RecordError(err)
		common.JSONError(w, http.StatusBadRequest, "INVALID_ORDER_ID", "invalid order identifier", nil)
		return
	}
	span.SetAttributes(attribute.String("order.id", result.OrderID))
	newStatus := normaliseWebhookStatus(result.Status)
	span.SetAttributes(attribute.String("payment.webhook.status", string(newStatus)))

	var res settlementResult
	err = txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
		var txErr error
		res, txErr = h.applyCallback(ctx, providerKey, orderUUID, newStatus, result)
		return txErr
	})
	if err != nil {
		span.RecordError(err)
		var we *webhookError
		if errors.As(err, &we) {
			if we.code == codeAmountMismatch && newStatus == dbgen.PaymentStatusPAID {
				// Drives the PaymentAmountMismatch alert (RUNBOOK "Payment
				// amount mismatch").
				obs.IncPaymentAmountMismatch(providerLabel)
				h.logger().Warn().
					Str("order_id", result.OrderID).
					Str("payment_id", cart.UUIDString(res.payment.ID)).
					Str("tenant_id", cart.UUIDString(res.order.TenantID)).
					Str("provider", providerLabel).
					Int64("expected_amount", expectedAmount(res.order, res.payment)).
					Int64("callback_amount", result.Amount).
					Msg("payment.amount_mismatch: PAID callback refused; its amount is missing or differs from the payment")
			} else {
				h.logger().Warn().
					Str("code", we.code).
					Str("order_id", result.OrderID).
					Str("payment_ref", result.PaymentRef).
					Str("provider", providerLabel).
					Str("payment_status", string(newStatus)).
					Msg("payment callback refused")
			}
			common.JSONError(w, we.status, we.code, we.message, nil)
			return
		}
		h.logger().Error().Err(err).Str("order_id", result.OrderID).Str("provider", providerLabel).Msg("payment callback settlement failed")
		// Midtrans repeats a 503 more often than a 500.
		common.JSONError(w, http.StatusServiceUnavailable, "SETTLEMENT_ERROR", msgWebhookUnavailable, nil)
		return
	}
	if res.refundEventOnly {
		span.SetAttributes(attribute.Bool("payment.webhook.refund_event_only", true))
	}
	if res.settled {
		h.afterSettlement(ctx, res.slugs)
	}
	h.announce(ctx, providerLabel, res)
	outcome = "success"
	if res.late {
		outcome = "late"
	}
	w.WriteHeader(http.StatusNoContent)
}

// callbackPayment picks the payment a callback applies to: the one created
// with ref at that provider, or the provider's latest one when it only names
// the order. A payment without a provider counts as anybody's; a transfer that
// staff confirmed ("manual") is nobody's. payments is ordered newest first.
func callbackPayment(payments []dbgen.Payment, provider, ref, reference string) (dbgen.Payment, bool) {
	for _, p := range payments {
		if p.Provider.String == provider && p.ProviderReference.String == reference && (ref == "" || p.IntentToken.String == ref) {
			return p, true
		}
	}
	for _, p := range payments {
		if ref == "" && reference == "" && p.Provider.String == "" {
			return p, true
		}
	}
	return dbgen.Payment{}, false
}

// expectedAmount is what a PAID callback must report: the payment's amount, or
// the order total for a payment stored without one.
func expectedAmount(order dbgen.Order, payment dbgen.Payment) int64 {
	if payment.Amount.Valid {
		return payment.Amount.Int64
	}
	return order.PricingTotal
}

// anotherPaymentIn reports whether a payment of the order other than id has
// one of the statuses.
func anotherPaymentIn(payments []dbgen.Payment, id pgtype.UUID, statuses ...dbgen.PaymentStatus) bool {
	for _, p := range payments {
		if p.ID != id && slices.Contains(statuses, p.Status) {
			return true
		}
	}
	return false
}

// applyCallback runs the settlement transaction for one provider callback.
func (h Webhook) applyCallback(ctx context.Context, providerKey string, orderID pgtype.UUID, newStatus dbgen.PaymentStatus, result WebhookVerifyResult) (settlementResult, error) {
	res := settlementResult{newStatus: newStatus}
	q := h.Q
	var tx pgx.Tx
	if h.Pool != nil {
		var err error
		tx, err = h.Pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			return res, fmt.Errorf("begin: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		q = h.Q.WithTx(tx)
	}
	order, err := q.GetOrderByIDForUpdate(ctx, orderID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return res, fail(http.StatusNotFound, "ORDER_NOT_FOUND", "order not found")
		}
		return res, fmt.Errorf("lock order: %w", err)
	}
	res.order = order
	payments, err := q.ListPaymentsByOrderForUpdate(ctx, orderID)
	if err != nil {
		return res, fmt.Errorf("load payments: %w", err)
	}
	payment, ok := callbackPayment(payments, providerKey, result.PaymentRef, result.Reference)
	if !ok {
		return res, fail(http.StatusNotFound, "PAYMENT_NOT_FOUND", "payment not found")
	}
	res.payment = payment
	captured := payment.Status == dbgen.PaymentStatusPAID || payment.Status == dbgen.PaymentStatusPARTIALLYREFUNDED
	if result.Chargeback && (payment.Status == dbgen.PaymentStatusREFUNDED || captured && newStatus == dbgen.PaymentStatusPENDING) {
		return res, h.noteChargeback(ctx, q, tx, order, payment, newStatus, result)
	}
	// Money is accepted only for exactly the requested amount. The other
	// statuses move no money: an amount they do report still has to match.
	mismatch := result.Amount != expectedAmount(order, payment)
	if newStatus != dbgen.PaymentStatusPAID {
		mismatch = result.Amount > 0 && payment.Amount.Valid && payment.Amount.Int64 != result.Amount
	}
	if mismatch {
		return res, fail(http.StatusBadRequest, codeAmountMismatch, "provider amount mismatch")
	}
	var origin dbgen.PaymentOriginRow
	if newStatus == dbgen.PaymentStatusFAILED && captured {
		if origin, err = q.PaymentOrigin(ctx, payment.ID); err != nil {
			return res, fmt.Errorf("load the origin of the payment: %w", err)
		}
		// The provider told that it was paid, so a refused card is an earlier try, and so is
		// what happened to another transaction.
		earlier := result.Denied && !origin.ByStaff ||
			result.TransactionID != "" && origin.TransactionID != "" && result.TransactionID != origin.TransactionID
		if earlier {
			return res, nil
		}
		res.reversed = true
	}
	if newStatus == dbgen.PaymentStatusPAID && captured && result.TransactionID != "" {
		if err := learnTransaction(ctx, q, order, payment, result); err != nil {
			return res, err
		}
	}
	if (isRefundWebhookStatus(newStatus) || isRefundWebhookStatus(payment.Status)) && !res.reversed {
		// Refund notifications, and any notification for a payment that has already
		// been (partially) refunded, are recorded as events only: the admin refund
		// flow is the single writer of payments.status and payments.refunded_amount.
		// A re-delivered settlement therefore cannot move a refunded payment back to
		// PAID, re-settle the order and voucher, or emit order.paid again.
		if err := q.InsertPaymentEvent(ctx, dbgen.InsertPaymentEventParams{
			PaymentID: payment.ID,
			Status:    newStatus,
			Payload:   result.ProviderPayload,
		}); err != nil {
			return res, fmt.Errorf("insert payment event: %w", err)
		}
		if captured && isRefundWebhookStatus(newStatus) {
			if err := noteOutsideRefund(ctx, q, order, payment, newStatus); err != nil {
				return res, err
			}
		}
		res.refundEventOnly = true
		if tx != nil {
			if err := tx.Commit(ctx); err != nil {
				return res, fmt.Errorf("commit: %w", err)
			}
		}
		return res, nil
	}
	if newStatus == dbgen.PaymentStatusFAILED && !result.Denied && result.TransactionID != "" &&
		(payment.Status == dbgen.PaymentStatusFAILED || payment.Status == dbgen.PaymentStatusEXPIRED) {
		// Another try has ended. Its settlement can still come, when the first delivery failed.
		if err := q.InsertPaymentEvent(ctx, dbgen.InsertPaymentEventParams{PaymentID: payment.ID, Status: newStatus, Payload: result.ProviderPayload}); err != nil {
			return res, fmt.Errorf("insert payment event: %w", err)
		}
	}
	held := result.UnderReview && payment.Status == dbgen.PaymentStatusPENDING
	if held || res.reversed {
		if held {
			until := pgtype.Timestamptz{Time: time.Now().Add(reviewHold), Valid: true}
			if err := q.HoldPaymentForReview(ctx, dbgen.HoldPaymentForReviewParams{ID: payment.ID, Until: until}); err != nil {
				return res, fmt.Errorf("hold payment: %w", err)
			}
		}
		before, err := q.ListReversedPayments(ctx, []pgtype.UUID{payment.ID})
		if err != nil {
			return res, fmt.Errorf("look for a reversal: %w", err)
		}
		// The payment and the order stay; the event tells staff what happened.
		if err := q.InsertPaymentEvent(ctx, dbgen.InsertPaymentEventParams{PaymentID: payment.ID, Status: newStatus, Payload: result.ProviderPayload}); err != nil {
			return res, fmt.Errorf("insert payment event: %w", err)
		}
		if res.reversed {
			if err := notifyOfReversal(ctx, q, order, payment, origin.IsSecond, before); err != nil {
				return res, err
			}
		}
	}
	if paymentTransitionAllowed(payment.Status, newStatus) {
		if err := q.UpdatePaymentStatus(ctx, dbgen.UpdatePaymentStatusParams{
			ID:              payment.ID,
			Status:          newStatus,
			ProviderPayload: result.ProviderPayload,
		}); err != nil {
			return res, fmt.Errorf("update payment: %w", err)
		}
		if err := q.InsertPaymentEvent(ctx, dbgen.InsertPaymentEventParams{
			PaymentID: payment.ID,
			Status:    newStatus,
			Payload:   result.ProviderPayload,
		}); err != nil {
			return res, fmt.Errorf("insert payment event: %w", err)
		}
		res.paymentChanged = true
	}
	if res.paymentChanged {
		switch newStatus {
		case dbgen.PaymentStatusPAID:
			// The callback about its end can have come first.
			if ended, err := q.ListReversedPayments(ctx, []pgtype.UUID{payment.ID}); err != nil {
				return res, fmt.Errorf("look for a reversal: %w", err)
			} else if len(ended) > 0 {
				if err := notifyOfReversal(ctx, q, order, payment, orderReachedPaid(order.Status), nil); err != nil {
					return res, err
				}
			}
			settled, slugs, notCommitted, err := h.settlePaid(ctx, q, order)
			if err != nil {
				return res, err
			}
			res.settled, res.slugs, res.notCommittedRows = settled, slugs, notCommitted
			res.late = !settled
			if settled {
				res.order.Status = dbgen.OrderStatusPAID
			} else if orderReachedPaid(order.Status) && anotherPaymentIn(payments, payment.ID,
				dbgen.PaymentStatusPAID, dbgen.PaymentStatusPARTIALLYREFUNDED, dbgen.PaymentStatusREFUNDED) {
				if err := h.recordDuplicateCapture(ctx, q, order, payment); err != nil {
					return res, err
				}
			}
		case dbgen.PaymentStatusFAILED, dbgen.PaymentStatusEXPIRED:
			// The order ends with its latest payment, unless another payment
			// can still be paid or already was. The checkout-expiry job ends
			// the order once the deadlines of all its payments have passed.
			latest := payments[0].ID == payment.ID
			paid := anotherPaymentIn(payments, payment.ID, dbgen.PaymentStatusPAID, dbgen.PaymentStatusPARTIALLYREFUNDED)
			open := anotherPaymentIn(payments, payment.ID, dbgen.PaymentStatusPENDING)
			res.superseded = !latest || paid || orderReachedPaid(order.Status)
			var proofs int64
			if order.Status == dbgen.OrderStatusPENDINGPAYMENT {
				// The customer paid by transfer instead and waits for staff to look at
				// the proof. The checkout-expiry job ends the order if nobody does.
				if proofs, err = q.CountPaymentProofs(ctx, order.ID); err != nil {
					return res, fmt.Errorf("count payment proofs: %w", err)
				}
				res.superseded = res.superseded || proofs > 0
			}
			if latest && !paid && !open && proofs == 0 && order.Status == dbgen.OrderStatusPENDINGPAYMENT {
				target := dbgen.OrderStatusCANCELLED
				if newStatus == dbgen.PaymentStatusEXPIRED {
					target = dbgen.OrderStatusEXPIRED
				}
				if _, err := q.UpdateOrderStatusIfAllowed(ctx, dbgen.UpdateOrderStatusIfAllowedParams{ID: order.ID, Status: target}); err != nil {
					if !errors.Is(err, pgx.ErrNoRows) {
						return res, fmt.Errorf("update order status: %w", err)
					}
				} else {
					if _, err := reservation.ReleaseOrder(ctx, q, order.ID, dbgen.InventoryReservationStatusRELEASED); err != nil {
						return res, err
					}
					res.orderCanceled = true
					res.order.Status = target
				}
			}
		}
	}
	if err := h.recordEvents(ctx, q, &res); err != nil {
		return res, err
	}
	if tx != nil {
		if err := tx.Commit(ctx); err != nil {
			return res, fmt.Errorf("commit: %w", err)
		}
	}
	return res, nil
}

// recordDuplicateCapture marks a payment captured for an order that another
// payment had already settled, so the refund-needed list can tell it from the
// payment that belongs to the order.
func (h Webhook) recordDuplicateCapture(ctx context.Context, q *dbgen.Queries, order dbgen.Order, payment dbgen.Payment) error {
	payload, err := json.Marshal(map[string]any{
		"event":       DuplicateCaptureEvent,
		"source":      "webhook",
		"orderId":     cart.UUIDString(order.ID),
		"orderStatus": string(order.Status),
	})
	if err != nil {
		return fmt.Errorf("encode duplicate capture event: %w", err)
	}
	if err := q.InsertPaymentEvent(ctx, dbgen.InsertPaymentEventParams{PaymentID: payment.ID, Status: dbgen.PaymentStatusPAID, Payload: payload}); err != nil {
		return fmt.Errorf("insert duplicate capture event: %w", err)
	}
	return nil
}

// settlePaid moves a PENDING_PAYMENT order to PAID through the status guard
// and commits its reservations, flash-sale quota and voucher. It returns
// settled=false, without touching anything, when the order is no longer
// payable. The caller holds the order row lock.
func (h Webhook) settlePaid(ctx context.Context, q *dbgen.Queries, order dbgen.Order) (bool, []string, int, error) {
	if _, err := q.UpdateOrderStatusIfAllowed(ctx, dbgen.UpdateOrderStatusIfAllowedParams{ID: order.ID, Status: dbgen.OrderStatusPAID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil, 0, nil
		}
		return false, nil, 0, fmt.Errorf("update order status: %w", err)
	}
	items, err := q.ListOrderItemsForStock(ctx, order.ID)
	if err != nil {
		return false, nil, 0, fmt.Errorf("list order items: %w", err)
	}
	reservations, err := q.ListInventoryReservationsByOrder(ctx, order.ID)
	if err != nil {
		return false, nil, 0, fmt.Errorf("list reservations: %w", err)
	}
	seen := map[string]struct{}{}
	var slugs []string
	for _, it := range items {
		if slug := strings.TrimSpace(it.Slug); slug != "" {
			if _, ok := seen[slug]; !ok {
				seen[slug] = struct{}{}
				slugs = append(slugs, slug)
			}
		}
	}
	notCommitted := 0
	for _, res := range reservations {
		if res.Status != dbgen.InventoryReservationStatusRESERVED {
			if res.Status != dbgen.InventoryReservationStatusCOMMITTED {
				notCommitted++
			}
			continue
		}
		if _, err := q.TransitionInventoryReservation(ctx, dbgen.TransitionInventoryReservationParams{
			ID:         res.ID,
			FromStatus: dbgen.InventoryReservationStatusRESERVED,
			ToStatus:   dbgen.InventoryReservationStatusCOMMITTED,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				notCommitted++
				continue
			}
			return false, nil, 0, fmt.Errorf("commit reservation: %w", err)
		}
	}
	if err := q.CommitFlashSaleReservations(ctx, order.ID); err != nil {
		return false, nil, 0, fmt.Errorf("commit flash-sale reservations: %w", err)
	}
	if h.Voucher != nil && order.AppliedVoucherCode.Valid {
		if code := strings.TrimSpace(order.AppliedVoucherCode.String); code != "" {
			// The order's discount is that of its bundles and its voucher.
			bundles, err := q.SumOrderBundleDiscount(ctx, order.ID)
			if err != nil {
				return false, nil, 0, fmt.Errorf("sum bundle discounts: %w", err)
			}
			amount := max(order.PricingDiscount-bundles, 0)
			// On the settlement transaction (vouchers are last in the lock
			// order): a failure rolls back the whole settlement.
			if err := h.Voucher.SettleTx(ctx, q, order.TenantID, code, order.ID, order.UserID, amount); err != nil {
				return false, nil, 0, fmt.Errorf("settle voucher: %w", err)
			}
		}
	}
	return true, slugs, notCommitted, nil
}

func (h Webhook) afterSettlement(ctx context.Context, slugs []string) {
	for _, slug := range slugs {
		h.invalidateProductCache(ctx, slug)
	}
	h.clearAnalyticsCache(ctx)
}

// recordEvents stores the domain events for the state changes of one payment, in the
// transaction of those changes.
func (h Webhook) recordEvents(ctx context.Context, q *dbgen.Queries, res *settlementResult) error {
	if h.Events == nil || !res.paymentChanged || res.superseded {
		return nil
	}
	order := res.order
	payload := map[string]any{
		"orderId":   cart.UUIDString(order.ID),
		"paymentId": cart.UUIDString(res.payment.ID),
		"tenantId":  cart.UUIDString(order.TenantID),
		"status":    string(res.newStatus),
	}
	var topics []string
	if res.late {
		// No email or other recipient field: payment.late must never notify
		// the customer (EmailNotifier sends to any payload "email").
		topics = append(topics, events.TopicPaymentLate)
		payload["orderStatus"] = string(order.Status)
		if order.UserID.Valid {
			payload["userId"] = cart.UUIDString(order.UserID)
		}
	} else {
		if err := events.AddCustomer(ctx, q, payload, order.UserID); err != nil {
			return err
		}
		switch res.newStatus {
		case dbgen.PaymentStatusPAID:
			topics = append(topics, events.TopicOrderPaid)
		case dbgen.PaymentStatusFAILED:
			topics = append(topics, events.TopicPaymentFailed)
		case dbgen.PaymentStatusEXPIRED:
			topics = append(topics, events.TopicPaymentExpired)
		}
		if res.orderCanceled {
			topics = append(topics, events.TopicOrderCanceled)
		}
	}
	for _, topic := range topics {
		ev, err := h.Events.Record(ctx, q, order.TenantID, topic, order.ID, payload)
		if err != nil {
			return err
		}
		res.events = append(res.events, ev)
	}
	return nil
}

// announce reports a committed change: it dispatches its events and counts what
// staff have to look at.
func (h Webhook) announce(ctx context.Context, providerLabel string, res settlementResult) {
	order := res.order
	logger := h.logger()
	if res.notCommittedRows > 0 {
		logger.Warn().Str("order_id", cart.UUIDString(order.ID)).Int("count", res.notCommittedRows).
			Msg("reservation_not_committed: order paid but some reservations were no longer RESERVED")
	}
	if res.late {
		if obs.PaymentLateTotal != nil {
			obs.PaymentLateTotal.WithLabelValues(providerLabel).Inc()
		}
		// Drives the PaymentRefundNeeded alert; the payment is listed by
		// GET /admin/payments/refund-needed until it is marked refunded.
		obs.IncPaymentRefundNeeded(providerLabel, obs.RefundReasonOrderNotPayable)
		logger.Warn().
			Str("order_id", cart.UUIDString(order.ID)).
			Str("payment_id", cart.UUIDString(res.payment.ID)).
			Str("tenant_id", cart.UUIDString(order.TenantID)).
			Str("order_status", string(order.Status)).
			Str("provider", providerLabel).
			Msg("payment.late: payment captured for an order that is no longer payable; refund required")
	}
	if res.reversed {
		logger.Warn().
			Str("order_id", cart.UUIDString(order.ID)).
			Str("payment_id", cart.UUIDString(res.payment.ID)).
			Str("tenant_id", cart.UUIDString(order.TenantID)).
			Str("order_status", string(order.Status)).
			Str("provider", providerLabel).
			Msg("payment.reversed: the provider cancelled a payment that was already captured; do not ship before it is clear")
	}
	h.Events.DispatchLogged(ctx, res.events...)
}

// PaymentReversedType is the notification staff get when a provider takes a captured
// payment back.
const PaymentReversedType = "payment.reversed"

// notifyOfReversal tells staff that the provider took a payment back. before is what was
// known of it.
func notifyOfReversal(ctx context.Context, q *dbgen.Queries, order dbgen.Order, payment dbgen.Payment, second bool, before []dbgen.ListReversedPaymentsRow) error {
	text, err := reversalText(ctx, q, order, payment, second, "Penyedia pembayaran menarik kembali")
	if err != nil {
		return err
	}
	if len(before) > 0 {
		if !before[0].OnlyRefunded {
			return nil // told already
		}
		text = paidTwiceText(order.OrderNumber.String)
	}
	return tellStaff(ctx, q, order, payment, "Pembayaran ditarik kembali", text)
}

func tellStaff(ctx context.Context, q *dbgen.Queries, order dbgen.Order, payment dbgen.Payment, title, body string) error {
	data, err := json.Marshal(map[string]any{rbac.StaffOrderKey: cart.UUIDString(order.ID), "paymentId": cart.UUIDString(payment.ID), "orderNumber": order.OrderNumber.String})
	if err != nil {
		return err
	}
	if _, err := q.NotifyStaff(ctx, dbgen.NotifyStaffParams{
		Type: PaymentReversedType, Title: title, Data: data, TenantID: order.TenantID, Roles: rbac.RolesWith(rbac.PermRefundsWrite), Body: body,
	}); err != nil {
		return fmt.Errorf("notify staff: %w", err)
	}
	return nil
}

// noteChargeback tells staff about money that left the store without an effect on the order:
// a chargeback after the customer had been refunded, or of a part.
func (h Webhook) noteChargeback(ctx context.Context, q *dbgen.Queries, tx pgx.Tx, order dbgen.Order, payment dbgen.Payment, status dbgen.PaymentStatus, result WebhookVerifyResult) error {
	// The provider can tell of a chargeback again, after staff marked the payment because of
	// the first time.
	known, err := q.HasChargeback(ctx, payment.ID)
	if err != nil {
		return fmt.Errorf("look for a chargeback: %w", err)
	}
	if err := q.InsertPaymentEvent(ctx, dbgen.InsertPaymentEventParams{PaymentID: payment.ID, Status: status, Payload: result.ProviderPayload}); err != nil {
		return fmt.Errorf("insert payment event: %w", err)
	}
	text := "Bank pelanggan menarik kembali sebagian pembayaran pesanan " + order.OrderNumber.String + ". Jumlahnya ada di dashboard penyedia pembayaran. Pesanan tidak berubah: periksa sebelum mengirim barang atau mengembalikan dana."
	if payment.Status == dbgen.PaymentStatusREFUNDED {
		text = paidTwiceText(order.OrderNumber.String)
	}
	if !known || status == dbgen.PaymentStatusPENDING {
		if err := tellStaff(ctx, q, order, payment, "Pembayaran ditarik kembali", text); err != nil {
			return err
		}
	}
	if tx == nil {
		return nil
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func paidTwiceText(number string) string {
	return "Dana pesanan " + number + " sudah dikembalikan kepada pelanggan, dan pembayarannya juga ditarik kembali. Toko membayar dua kali: ajukan keberatan di dashboard penyedia pembayaran."
}

// TellPaidTwice tells staff that a refund went out for a payment that was taken back.
func TellPaidTwice(ctx context.Context, q *dbgen.Queries, orderID, paymentID pgtype.UUID) error {
	order, err := q.GetOrderByID(ctx, orderID)
	if err != nil {
		return fmt.Errorf("load order: %w", err)
	}
	return tellStaff(ctx, q, order, dbgen.Payment{ID: paymentID}, "Pembayaran ditarik kembali", paidTwiceText(order.OrderNumber.String))
}

// noteOutsideRefund tells staff about a refund that somebody made in the provider's
// dashboard. Called after its event was stored.
func noteOutsideRefund(ctx context.Context, q *dbgen.Queries, order dbgen.Order, payment dbgen.Payment, status dbgen.PaymentStatus) error {
	if ours, err := q.HasRefunds(ctx, dbgen.HasRefundsParams{OrderID: order.ID, PaymentID: payment.ID}); err != nil {
		return fmt.Errorf("look for refunds: %w", err)
	} else if ours {
		// The provider repeats what was refunded here. It says "all" for a payment that was
		// refunded here in part when somebody refunded the rest in the dashboard.
		if status != dbgen.PaymentStatusREFUNDED || payment.Status != dbgen.PaymentStatusPARTIALLYREFUNDED {
			return nil
		}
		if open, err := q.HasOpenRefund(ctx, order.ID); err != nil || open {
			return err
		}
	}
	origin, err := q.PaymentOrigin(ctx, payment.ID)
	if err != nil {
		return fmt.Errorf("load the origin of the payment: %w", err)
	}
	const title = "Dana dikembalikan di luar toko"
	number := order.OrderNumber.String
	if status == dbgen.PaymentStatusPARTIALLYREFUNDED {
		if origin.IsSecond || order.Status == dbgen.OrderStatusCANCELLED || order.Status == dbgen.OrderStatusEXPIRED {
			return tellStaff(ctx, q, order, payment, title, "Sebagian pembayaran pesanan "+number+" (referensi "+gatewayReference(payment)+
				") dikembalikan melalui dashboard penyedia pembayaran. Pembayaran ini harus dikembalikan seluruhnya: kembalikan sisanya saja, "+
				"bukan jumlah pada daftar pengembalian dana, lalu tandai sebagai sudah dikembalikan. Jangan catat pada pengajuan retur.")
		}
		return tellStaff(ctx, q, order, payment, title, "Sebagian pembayaran pesanan "+number+
			" dikembalikan melalui dashboard penyedia pembayaran. Pesanan dan laporan di sini tidak berubah. "+
			"Jika ada pengajuan retur, catat pengembalian ini pada retur itu dengan metode manual dan jumlah yang dikembalikan, bukan lewat gateway"+askOperator)
	}
	const what = "Di dashboard penyedia pembayaran, dana dikembalikan untuk"
	if open, err := q.GetOpenReturnStatus(ctx, order.ID); err != nil {
		return fmt.Errorf("look for a return: %w", err)
	} else if open != "" && !origin.IsSecond {
		text := what + " pembayaran pesanan " + number + ". Jangan transfer apa pun kepada pelanggan. " +
			"Catat pengembalian ini pada pengajuan retur pesanan itu dengan metode manual, bukan lewat gateway" + askOperator
		if other, err := anotherPaymentLeft(ctx, q, order, payment); err != nil {
			return err
		} else if other {
			text += " Pesanan ini dibayar dua kali: urus pembayaran yang lain setelah retur itu selesai, menurut daftar pengembalian dana."
		}
		return tellStaff(ctx, q, order, payment, title, text)
	}
	text, err := reversalText(ctx, q, order, payment, origin.IsSecond, what)
	if err != nil {
		return err
	}
	return tellStaff(ctx, q, order, payment, title, text)
}

// askOperator: the admin area of the storefront may not have the choice yet.
const askOperator = "; bila pilihan itu tidak ada, minta pengelola sistem mencatatnya."

// learnTransaction remembers which try was paid when staff had confirmed the payment before
// the provider told. Something that happened to another try may have looked like a reversal.
func learnTransaction(ctx context.Context, q *dbgen.Queries, order dbgen.Order, payment dbgen.Payment, result WebhookVerifyResult) error {
	origin, err := q.PaymentOrigin(ctx, payment.ID)
	if err != nil {
		return fmt.Errorf("load the origin of the payment: %w", err)
	}
	if !origin.ByStaff || origin.TransactionID != "" {
		return nil
	}
	before, err := q.ListReversedPayments(ctx, []pgtype.UUID{payment.ID})
	if err != nil {
		return fmt.Errorf("look for a reversal: %w", err)
	}
	if err := q.InsertPaymentEvent(ctx, dbgen.InsertPaymentEventParams{PaymentID: payment.ID, Status: dbgen.PaymentStatusPAID, Payload: result.ProviderPayload}); err != nil {
		return fmt.Errorf("insert payment event: %w", err)
	}
	after, err := q.ListReversedPayments(ctx, []pgtype.UUID{payment.ID})
	if err != nil {
		return fmt.Errorf("look for a reversal: %w", err)
	}
	if len(before) == 0 && len(after) > 0 { // the end of this try came before staff confirmed it
		return notifyOfReversal(ctx, q, order, payment, origin.IsSecond, nil)
	}
	if len(before) == 0 || len(after) > 0 {
		return nil
	}
	return tellStaff(ctx, q, order, payment, "Pembayaran ternyata diterima", "Penyedia pembayaran memastikan bahwa pembayaran pesanan "+order.OrderNumber.String+
		" sudah diterima. Pemberitahuan sebelumnya tentang pembayaran yang ditarik kembali tidak berlaku.")
}

// reversalText tells staff what is left to do after the money of a payment left the store.
func reversalText(ctx context.Context, q *dbgen.Queries, order dbgen.Order, payment dbgen.Payment, second bool, what string) (string, error) {
	other, err := anotherPaymentLeft(ctx, q, order, payment)
	if err != nil {
		return "", err
	}
	if other && !second && wasSent(order.Status) {
		if open, err := q.GetOpenReturnStatus(ctx, order.ID); err != nil {
			return "", fmt.Errorf("look for a return: %w", err)
		} else if open != "" {
			return what + " salah satu dari dua pembayaran pesanan " + order.OrderNumber.String + " (referensi " + gatewayReference(payment) + "). " +
				"Ada pengajuan retur. Selama barang belum kembali, jangan transfer apa pun kepada pelanggan. Begitu barang diterima kembali, " +
				"pembayaran yang lain milik pelanggan: kembalikan menurut daftar pengembalian dana, tandai sebagai sudah dikembalikan, lalu tolak returnya.", nil
		}
	}
	return whatIsLeft(order, gatewayReference(payment), second, other, what), nil
}

func wasSent(status dbgen.OrderStatus) bool {
	return status == dbgen.OrderStatusSHIPPED || status == dbgen.OrderStatusOUTFORDELIVERY || status == dbgen.OrderStatusDELIVERED
}

// anotherPaymentLeft tells whether the store still has the money of another payment.
func anotherPaymentLeft(ctx context.Context, q *dbgen.Queries, order dbgen.Order, payment dbgen.Payment) (bool, error) {
	payments, err := q.ListPaymentsByOrderForUpdate(ctx, order.ID)
	if err != nil {
		return false, fmt.Errorf("load payments: %w", err)
	}
	var others []pgtype.UUID
	for _, p := range payments {
		if p.ID != payment.ID && (p.Status == dbgen.PaymentStatusPAID || p.Status == dbgen.PaymentStatusPARTIALLYREFUNDED) {
			others = append(others, p.ID)
		}
	}
	gone, err := q.ListReversedPayments(ctx, others)
	if err != nil {
		return false, fmt.Errorf("look for reversals: %w", err)
	}
	return len(others) > len(gone), nil
}

// whatIsLeft is the text of reversalText. The page with the refunds asks staff to pay the
// customer. That is right only for the other payment of an order that was paid twice, and
// only when the goods were not sent. second: the order was paid by the other payment.
// otherIn: the store still has that one.
func whatIsLeft(order dbgen.Order, reference string, second, otherIn bool, what string) string {
	number := order.OrderNumber.String
	const payNobody = "Jangan transfer apa pun kepada pelanggan"
	if !otherIn {
		text := what + " pembayaran pesanan " + number + ", jadi uangnya tidak ada lagi pada toko. " + payNobody + ". "
		switch order.Status {
		case dbgen.OrderStatusPACKED:
			return text + "Jangan kirim paketnya. Pesanan yang sudah dikemas dibatalkan oleh pengelola sistem."
		case dbgen.OrderStatusSHIPPED, dbgen.OrderStatusOUTFORDELIVERY, dbgen.OrderStatusDELIVERED:
			return text + "Paket sudah dikirim dan pesanan tidak dapat dibatalkan lagi: catat kerugiannya di pembukuan."
		case dbgen.OrderStatusCANCELLED, dbgen.OrderStatusEXPIRED:
			return text + "Pesanan sudah berakhir: cukup tandai pembayarannya sebagai sudah dikembalikan."
		}
		return text + "Jangan kirim barang: batalkan pesanan, lalu cukup tandai pembayarannya sebagai sudah dikembalikan."
	}
	ended := order.Status == dbgen.OrderStatusCANCELLED || order.Status == dbgen.OrderStatusEXPIRED
	if second && !ended {
		return what + " pembayaran kedua pesanan " + number + ". Pesanan tetap lunas. " + payNobody +
			": cukup tandai pembayaran kedua itu sebagai sudah dikembalikan."
	}
	text := what + " salah satu dari dua pembayaran pesanan " + number + " (referensi " + reference + "). "
	const giveBack = "kembalikan pembayaran yang lain itu kepada pelanggan, lalu tandai keduanya sebagai sudah dikembalikan."
	switch order.Status {
	case dbgen.OrderStatusSHIPPED, dbgen.OrderStatusOUTFORDELIVERY, dbgen.OrderStatusDELIVERED:
		return text + "Paketnya sudah dikirim, dan pembayaran yang lain membayarnya. " + payNobody +
			": cukup tandai pembayaran pesanan ini pada daftar pengembalian dana sebagai sudah dikembalikan."
	case dbgen.OrderStatusCANCELLED, dbgen.OrderStatusEXPIRED:
		return text + "Pembayaran yang lain masih ada pada toko dan milik pelanggan: " + giveBack
	case dbgen.OrderStatusPACKED:
		return text + "Jangan kirim paketnya: minta pengelola sistem membatalkan pesanan. Pembayaran yang lain masih ada pada toko dan milik pelanggan: " + giveBack
	}
	return text + "Pembayaran yang lain masih ada pada toko dan milik pelanggan: batalkan pesanan, " + giveBack
}

// reviewHold is how long an order waits for the provider's decision about a card.
// Midtrans decides by the next day.
const reviewHold = 48 * time.Hour

// replayPending is how long a callback that is being handled keeps its repetition away.
// When the process dies meanwhile, the provider's next try must come through.
const replayPending = 2 * time.Minute

// paymentTransitionAllowed decides whether a callback changes the payment.
// PAID is applied unless the payment is already PAID, PARTIALLY_REFUNDED or
// REFUNDED (so a late payment after the worker expired the intent is still
// recorded); FAILED and EXPIRED only replace PENDING; PENDING and the refund
// statuses never overwrite anything (applyCallback records refund
// notifications as events only; the admin refund flow owns refund state).
func paymentTransitionAllowed(current, next dbgen.PaymentStatus) bool {
	switch next {
	case dbgen.PaymentStatusPAID:
		return current != dbgen.PaymentStatusPAID && current != dbgen.PaymentStatusREFUNDED &&
			current != dbgen.PaymentStatusPARTIALLYREFUNDED
	case dbgen.PaymentStatusFAILED, dbgen.PaymentStatusEXPIRED:
		return current == dbgen.PaymentStatusPENDING
	default:
		return false
	}
}

func (h Webhook) logger() *zerolog.Logger {
	if h.Logger != nil {
		return h.Logger
	}
	nop := zerolog.Nop()
	return &nop
}

func (h Webhook) invalidateProductCache(ctx context.Context, slug string) {
	if strings.TrimSpace(slug) == "" {
		return
	}
	if h.CatalogCache != nil {
		h.CatalogCache.InvalidateProduct(ctx, slug)
	}
}

func (h Webhook) clearAnalyticsCache(ctx context.Context) {
	if h.Analytics != nil {
		h.Analytics.Clear(ctx)
	}
}

func normaliseWebhookStatus(status string) dbgen.PaymentStatus {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "PAID", "SUCCESS", "SETTLED":
		return dbgen.PaymentStatusPAID
	case "FAILED", "CANCELED", "DENY":
		return dbgen.PaymentStatusFAILED
	case "EXPIRED":
		return dbgen.PaymentStatusEXPIRED
	case "REFUNDED", "REFUND":
		return dbgen.PaymentStatusREFUNDED
	case "PARTIALLY_REFUNDED", "PARTIAL_REFUND":
		return dbgen.PaymentStatusPARTIALLYREFUNDED
	default:
		return dbgen.PaymentStatusPENDING
	}
}

// isRefundWebhookStatus reports whether a normalised webhook status is a refund
// notification, which is recorded as a payment event without changing the payment.
func isRefundWebhookStatus(s dbgen.PaymentStatus) bool {
	return s == dbgen.PaymentStatusREFUNDED || s == dbgen.PaymentStatusPARTIALLYREFUNDED
}
