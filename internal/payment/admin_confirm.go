package payment

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/db/txretry"
	"github.com/noah-isme/backend-toko/internal/tenant"
)

const maxConfirmNoteLen = 500

type confirmPaymentRequest struct {
	Note string `json:"note"`
	// Method tells how the money came: "transfer" (the default) past the payment
	// provider, or "gateway" through it, when its callback did not settle the order.
	Method string `json:"method"`
	// PaymentID names the payment the money came with, when the order has several at the
	// provider (method "gateway").
	PaymentID string `json:"paymentId"`
}

const (
	methodTransfer = "transfer"
	methodGateway  = "gateway"
)

type confirmPaymentResponse struct {
	OrderID       string `json:"orderId"`
	OrderStatus   string `json:"orderStatus"`
	PaymentID     string `json:"paymentId"`
	PaymentStatus string `json:"paymentStatus"`
}

// AdminConfirmPayment handles POST /api/v1/admin/orders/{id}/confirm-payment.
//
// It is the recovery path for manual bank transfers: after an admin has
// verified the customer's transfer (usually from an uploaded payment proof),
// the order is settled exactly like a PAID provider callback, under the same
// order row lock: a payment of its own, PAID with a payment_events row (source
// "admin"), so that a payment through the provider's link, which stays open, is
// noticed as a second one;
// status guard PENDING_PAYMENT->PAID, reservations and flash-sale quota
// committed, voucher settled, order.paid emitted. Only PENDING_PAYMENT orders
// of the caller's tenant can be confirmed; EXPIRED or CANCELLED orders return
// 409 because their stock has already been released.
//
// The route sits in the admin group, so the admin role check and the audit
// log middleware apply.
func (h Webhook) AdminConfirmPayment(w http.ResponseWriter, r *http.Request) {
	if h.Q == nil || h.Pool == nil {
		common.JSONError(w, http.StatusInternalServerError, "PAYMENT_NOT_CONFIGURED", "payment confirmation unavailable", nil)
		return
	}
	ctx := r.Context()
	tenantRaw, ok := tenant.FromContext(ctx)
	if !ok {
		common.JSONError(w, http.StatusBadRequest, "TENANT_REQUIRED", "tenant is required", nil)
		return
	}
	tenantID, err := cart.ToUUID(tenantRaw)
	if err != nil {
		common.JSONError(w, http.StatusBadRequest, "TENANT_REQUIRED", "invalid tenant", nil)
		return
	}
	orderID, err := cart.ToUUID(chi.URLParam(r, "id"))
	if err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid order id", nil)
		return
	}
	var req confirmPaymentRequest
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid payload", nil)
			return
		}
	}
	req.Note = strings.TrimSpace(req.Note)
	if utf8.RuneCountInString(req.Note) > maxConfirmNoteLen {
		common.JSONError(w, http.StatusBadRequest, "VALIDATION_ERROR", fmt.Sprintf("note must be at most %d characters", maxConfirmNoteLen), nil)
		return
	}
	switch req.Method {
	case "":
		req.Method = methodTransfer
	case methodTransfer, methodGateway:
	default:
		common.WriteError(w, r, common.ErrValidation("method", "method must be transfer or gateway"), "confirm payment")
		return
	}
	actorID, _ := common.UserID(ctx)
	var paymentID pgtype.UUID
	if req.PaymentID != "" {
		if paymentID, ok = common.ParseUUID(req.PaymentID); !ok || req.Method != methodGateway {
			common.WriteError(w, r, common.ErrValidation("paymentId", "paymentId must be the id of a payment, with method gateway"), "confirm payment")
			return
		}
	}
	eventPayload, _ := json.Marshal(map[string]any{"source": "admin", "reason": "manual_confirmation", "actorId": actorID, "note": req.Note, "method": req.Method})

	var res settlementResult
	err = txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
		var txErr error
		res, txErr = h.confirmManualPayment(ctx, tenantID, orderID, req.Method, paymentID, eventPayload)
		return txErr
	})
	if err != nil {
		var we *webhookError
		if errors.As(err, &we) {
			common.JSONError(w, we.status, we.code, we.message, we.details)
			return
		}
		common.WriteError(w, r, err, "confirm payment")
		return
	}
	h.afterSettlement(ctx, res.slugs)
	h.announce(ctx, "admin", res)
	common.JSON(w, http.StatusOK, map[string]any{"data": confirmPaymentResponse{
		OrderID:       cart.UUIDString(res.order.ID),
		OrderStatus:   string(dbgen.OrderStatusPAID),
		PaymentID:     cart.UUIDString(res.payment.ID),
		PaymentStatus: string(dbgen.PaymentStatusPAID),
	}})
}

// paymentToConfirm picks the payment an admin confirmation settles the order
// with: the one that is already PAID if there is one, so the same money is not
// recorded twice, else the latest. It returns the zero payment for an order
// without payments and 409 INVALID_STATE when money was already returned.
// payments is ordered newest first.
func paymentToConfirm(payments []dbgen.Payment) (dbgen.Payment, error) {
	for _, p := range payments {
		if p.Status == dbgen.PaymentStatusPARTIALLYREFUNDED {
			return dbgen.Payment{}, fail(http.StatusConflict, "INVALID_STATE", "a payment of this order was partially refunded")
		}
	}
	for _, p := range payments {
		if p.Status == dbgen.PaymentStatusPAID {
			return p, nil
		}
	}
	if len(payments) == 0 {
		return dbgen.Payment{}, nil
	}
	if payments[0].Status == dbgen.PaymentStatusREFUNDED {
		return dbgen.Payment{}, fail(http.StatusConflict, "INVALID_STATE", "the latest payment was refunded")
	}
	return payments[0], nil
}

// gatewayReference is how staff find a payment in the dashboard of the provider.
func gatewayReference(p dbgen.Payment) string {
	if p.Provider.String == "midtrans" {
		return cmp.Or(p.ProviderReference.String, cart.UUIDString(p.OrderID))
	}
	return p.IntentToken.String
}

// gatewayPayment picks the payment at the provider that staff confirm. With several,
// staff have to say which one was paid: the callback of another one would look like a
// second payment, to be refunded.
func gatewayPayment(payments []dbgen.Payment, id pgtype.UUID) (dbgen.Payment, error) {
	var found []dbgen.Payment
	choices := []map[string]any{}
	for _, p := range payments {
		if p.Provider.String == "manual" || id.Valid && p.ID != id {
			continue
		}
		found = append(found, p)
		choices = append(choices, map[string]any{
			"paymentId": cart.UUIDString(p.ID), "provider": p.Provider.String, "reference": gatewayReference(p),
			"status": string(p.Status), "createdAt": p.CreatedAt.Time.UTC(),
		})
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case id.Valid:
		return dbgen.Payment{}, fail(http.StatusNotFound, "NOT_FOUND", "payment not found")
	case len(found) == 0:
		return dbgen.Payment{}, nil
	}
	return dbgen.Payment{}, &webhookError{
		status: http.StatusConflict, code: "PAYMENT_AMBIGUOUS", message: "the order has several payments at the provider; send the paymentId of the one that was paid",
		details: map[string]any{"payments": choices},
	}
}

func (h Webhook) confirmManualPayment(ctx context.Context, tenantID, orderID pgtype.UUID, method string, paymentID pgtype.UUID, eventPayload []byte) (settlementResult, error) {
	res := settlementResult{newStatus: dbgen.PaymentStatusPAID}
	tx, err := h.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return res, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := h.Q.WithTx(tx)

	order, err := q.GetOrderByIDForUpdate(ctx, orderID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return res, fail(http.StatusNotFound, "NOT_FOUND", "order not found")
		}
		return res, fmt.Errorf("lock order: %w", err)
	}
	if order.TenantID != tenantID {
		return res, fail(http.StatusNotFound, "NOT_FOUND", "order not found")
	}
	if order.Status != dbgen.OrderStatusPENDINGPAYMENT {
		return res, fail(http.StatusConflict, "INVALID_STATE", "only pending_payment orders can be confirmed")
	}
	res.order = order

	payments, err := q.ListPaymentsByOrderForUpdate(ctx, orderID)
	if err != nil {
		return res, fmt.Errorf("load payments: %w", err)
	}
	payment, err := paymentToConfirm(payments)
	if err != nil {
		return res, err
	}
	if method == methodGateway && payment.Status != dbgen.PaymentStatusPAID {
		if payment, err = gatewayPayment(payments, paymentID); err != nil {
			return res, err
		}
	}
	if method == methodTransfer && payment.Status != dbgen.PaymentStatusPAID {
		// The provider got nothing. Its intent is over, but its link may still work.
		if err := expireOpenPayments(ctx, q, orderID, eventPayload); err != nil {
			return res, err
		}
		payment = dbgen.Payment{Channel: payment.Channel}
	}
	switch {
	case !payment.ID.Valid:
		// What the customer chose stays the payment method of the order.
		channel := payment.Channel
		if channel.String == "" {
			channel = pgtype.Text{String: "bank_transfer", Valid: true}
		}
		payment, err = q.CreatePayment(ctx, dbgen.CreatePaymentParams{
			OrderID:         orderID,
			Provider:        pgtype.Text{String: "manual", Valid: true},
			Channel:         channel,
			Status:          dbgen.PaymentStatusPAID,
			ProviderPayload: eventPayload,
			Amount:          pgtype.Int8{Int64: order.PricingTotal, Valid: true},
			TenantID:        order.TenantID,
		})
		if err != nil {
			return res, fmt.Errorf("create payment: %w", err)
		}
	case payment.Status != dbgen.PaymentStatusPAID:
		if err := q.UpdatePaymentStatus(ctx, dbgen.UpdatePaymentStatusParams{ID: payment.ID, Status: dbgen.PaymentStatusPAID, ProviderPayload: eventPayload}); err != nil {
			return res, fmt.Errorf("update payment: %w", err)
		}
	}
	if err := q.InsertPaymentEvent(ctx, dbgen.InsertPaymentEventParams{PaymentID: payment.ID, Status: dbgen.PaymentStatusPAID, Payload: eventPayload}); err != nil {
		return res, fmt.Errorf("insert payment event: %w", err)
	}
	res.payment = payment
	res.paymentChanged = true

	settled, slugs, notCommitted, err := h.settlePaid(ctx, q, order)
	if err != nil {
		return res, err
	}
	if !settled {
		return res, fail(http.StatusConflict, "INVALID_STATE", "only pending_payment orders can be confirmed")
	}
	res.settled, res.slugs, res.notCommittedRows = true, slugs, notCommitted
	res.order.Status = dbgen.OrderStatusPAID
	if err := h.recordEvents(ctx, q, &res); err != nil {
		return res, err
	}
	if err := tx.Commit(ctx); err != nil {
		return res, fmt.Errorf("commit: %w", err)
	}
	return res, nil
}

// expireOpenPayments ends the open intents of an order, each with a payment event.
func expireOpenPayments(ctx context.Context, q *dbgen.Queries, orderID pgtype.UUID, eventPayload []byte) error {
	ids, err := q.ExpirePendingPaymentsByOrder(ctx, orderID)
	if err != nil {
		return fmt.Errorf("expire open payments: %w", err)
	}
	for _, id := range ids {
		if err := q.InsertPaymentEvent(ctx, dbgen.InsertPaymentEventParams{PaymentID: id, Status: dbgen.PaymentStatusEXPIRED, Payload: eventPayload}); err != nil {
			return fmt.Errorf("insert payment event: %w", err)
		}
	}
	return nil
}
