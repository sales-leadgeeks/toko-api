package order

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/db/txretry"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/reservation"
)

type Handler struct {
	Q *dbgen.Queries
	// Pool runs the cancel transaction.
	Pool *pgxpool.Pool
	// Alerts, when set, is kicked after a cancellation releases stock so the
	// alerts runner drains the outbox promptly. Kick never blocks.
	Alerts AlertKicker
	// Events, when set, receives order.canceled.
	Events *events.Bus
}

// AlertKicker wakes the background alerts runner (alerts.Runner).
type AlertKicker interface {
	Kick()
}

var (
	errOrderNotFound       = errors.New("order not found")
	errOrderNotCancellable = errors.New("order not cancellable")
)

// caller returns the signed-in user and the store of the request, or writes the
// error answer.
func caller(w http.ResponseWriter, r *http.Request) (userID, tenantID pgtype.UUID, ok bool) {
	if userID, ok = common.UserUUID(r); !ok {
		common.JSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return userID, tenantID, false
	}
	if tenantID, ok = common.TenantUUID(r); !ok {
		common.JSONError(w, http.StatusBadRequest, "MISSING_TENANT", "tenant is required", nil)
	}
	return userID, tenantID, ok
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	if h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "order queries not configured", nil)
		return
	}
	uID, tID, ok := caller(w, r)
	if !ok {
		return
	}
	page, perPage := common.ParsePagination(r, 20)
	if perPage > 100 {
		perPage = 100
	}
	offset := int32((page - 1) * perPage)
	total, err := h.Q.CountOrdersForUser(r.Context(), dbgen.CountOrdersForUserParams{UserID: uID, TenantID: tID})
	if err != nil {
		common.WriteError(w, r, err, "count orders")
		return
	}
	orders, err := h.Q.ListOrdersForUser(r.Context(), dbgen.ListOrdersForUserParams{UserID: uID, TenantID: tID, LimitValue: int32(perPage), OffsetValue: offset})
	if err != nil {
		common.WriteError(w, r, err, "list orders")
		return
	}
	response := make([]map[string]any, 0, len(orders))
	for _, ord := range orders {
		status := strings.ToLower(string(ord.Status))

		response = append(response, map[string]any{
			"id":            cart.UUIDString(ord.ID),
			"orderNumber":   nullableText(ord.OrderNumber),
			"status":        status,
			"statusLabel":   statusLabel(status),
			"total":         ord.PricingTotal,
			"currency":      ord.Currency,
			"itemCount":     ord.ItemCount,
			"thumbnailUrl":  ord.ThumbnailUrl,
			"paymentMethod": ord.PaymentChannel,
			"createdAt":     ord.CreatedAt,
			"updatedAt":     ord.UpdatedAt,
		})
	}
	w.Header().Set("X-Total-Count", strconv.FormatInt(total, 10))
	common.JSON(w, http.StatusOK, map[string]any{
		"data": response,
		"pagination": common.Pagination{
			Page:       page,
			PerPage:    perPage,
			TotalItems: int(total),
		},
	})
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	if h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "order queries not configured", nil)
		return
	}
	uID, tID, ok := caller(w, r)
	if !ok {
		return
	}
	oID, ok := common.ParseUUID(chi.URLParam(r, "orderId"))
	if !ok {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid order id", nil)
		return
	}
	ord, err := h.Q.GetOrderByIDForUser(r.Context(), dbgen.GetOrderByIDForUserParams{ID: oID, UserID: uID, TenantID: tID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "order not found", nil)
			return
		}
		common.WriteError(w, r, err, "load order")
		return
	}

	status := strings.ToLower(string(ord.Status))

	items, err := h.Q.ListOrderItemsByOrder(r.Context(), ord.ID)
	if err != nil {
		common.WriteError(w, r, err, "load order items")
		return
	}

	itemCount := int64(len(items))
	thumbnailUrl := ""
	responseItems := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if thumbnailUrl == "" {
			thumbnailUrl = it.ImageUrl
		}
		item := map[string]any{
			"id":           cart.UUIDString(it.ID),
			"productId":    cart.UUIDString(it.ProductID),
			"productTitle": it.Title,
			"productSlug":  it.Slug,
			"qty":          it.Qty,
			"unitPrice":    it.UnitPrice,
			"subtotal":     it.Subtotal,
			"imageUrl":     it.ImageUrl,
		}
		if it.VariantID.Valid {
			item["variantId"] = cart.UUIDString(it.VariantID)
		}
		responseItems = append(responseItems, item)
	}

	paymentMethod := ""
	paymentObj := map[string]any{
		"method":      "",
		"methodLabel": "",
		"status":      "pending",
	}
	// A failure must not look like an order without a payment or a shipment.
	pay, err := h.Q.GetCurrentPaymentByOrder(r.Context(), ord.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		common.WriteError(w, r, err, "load payment")
		return
	}
	if err == nil {
		if pay.Channel.Valid {
			paymentMethod = pay.Channel.String
		}
		paymentObj["method"] = paymentMethod
		paymentObj["methodLabel"] = paymentMethodLabel(paymentMethod)
		paymentObj["status"] = paymentStatusLabel(string(pay.Status))
		if pay.RedirectUrl.Valid && pay.RedirectUrl.String != "" {
			paymentObj["paymentUrl"] = pay.RedirectUrl.String
		}
		if pay.ExpiresAt.Valid {
			paymentObj["expiryAt"] = pay.ExpiresAt
		}
	}

	shippingObj := (*map[string]any)(nil)
	ship, err := h.Q.GetShipmentByOrder(r.Context(), ord.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		common.WriteError(w, r, err, "load shipment")
		return
	}
	if err == nil {
		s := map[string]any{
			"courier":   textOrEmpty(ship.Courier),
			"service":   shippingService(ord.ShippingOption),
			"shippedAt": ship.ShippedAt,
		}
		if ship.TrackingNumber.Valid {
			s["trackingNumber"] = ship.TrackingNumber.String
		}
		shippingObj = &s
	}

	voucherObj := (*map[string]any)(nil)
	if ord.AppliedVoucherCode.Valid && ord.AppliedVoucherCode.String != "" {
		// The order's discount is that of its bundles and its voucher.
		bundles, err := h.Q.SumOrderBundleDiscount(r.Context(), ord.ID)
		if err != nil {
			common.WriteError(w, r, err, "load bundles")
			return
		}
		voucherObj = &map[string]any{
			"code":     ord.AppliedVoucherCode.String,
			"discount": max(ord.PricingDiscount-bundles, 0),
		}
	}

	var userObj any = nil
	if ord.UserID.Valid {
		user, err := h.Q.GetUserByID(r.Context(), ord.UserID)
		if err != nil {
			common.WriteError(w, r, err, "load customer")
			return
		}
		userObj = map[string]any{
			"id":    cart.UUIDString(user.ID),
			"name":  user.Name,
			"email": user.Email,
		}
	}

	statusHistory := buildStatusHistory(ord, status)

	result := map[string]any{
		"id":              cart.UUIDString(ord.ID),
		"orderNumber":     nullableText(ord.OrderNumber),
		"status":          status,
		"statusLabel":     statusLabel(status),
		"total":           ord.PricingTotal,
		"currency":        ord.Currency,
		"itemCount":       itemCount,
		"thumbnailUrl":    thumbnailUrl,
		"paymentMethod":   paymentMethod,
		"createdAt":       ord.CreatedAt,
		"updatedAt":       ord.UpdatedAt,
		"user":            userObj,
		"items":           responseItems,
		"shippingAddress": jsonValue(ord.ShippingAddress, len(ord.ShippingAddress) > 0),
		"pricing": map[string]any{
			"subtotal": ord.PricingSubtotal,
			"discount": ord.PricingDiscount,
			"tax":      ord.PricingTax,
			"shipping": ord.PricingShipping,
			"total":    ord.PricingTotal,
		},
		"payment":       paymentObj,
		"notes":         nullableText(ord.Notes),
		"statusHistory": statusHistory,
	}
	if voucherObj != nil {
		result["voucher"] = *voucherObj
	}
	if shippingObj != nil {
		result["shipping"] = *shippingObj
	}

	common.JSON(w, http.StatusOK, map[string]any{"data": result})
}

func (h *Handler) Cancel(w http.ResponseWriter, r *http.Request) {
	if h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "order queries not configured", nil)
		return
	}
	uID, tID, ok := caller(w, r)
	if !ok {
		return
	}
	oID, ok := common.ParseUUID(chi.URLParam(r, "orderId"))
	if !ok {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid order id", nil)
		return
	}
	if h.Pool == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "order database not configured", nil)
		return
	}
	// Lock the order and cancel through the status guard so a cancel racing
	// the payment webhook or the checkout-expiry job can neither overwrite a
	// PAID/EXPIRED order nor release its stock twice.
	var canceled, unreviewed dbgen.DomainEvent
	err := txretry.Run(r.Context(), txretry.DefaultAttempts, func(ctx context.Context) error {
		tx, err := h.Pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		qtx := h.Q.WithTx(tx)
		ord, err := qtx.GetOrderByIDForUpdate(ctx, oID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errOrderNotFound
			}
			return err
		}
		if !ord.UserID.Valid || ord.UserID != uID || ord.TenantID != tID {
			return errOrderNotFound
		}
		// The guard also allows PAID->CANCELLED (admin flow); customers may
		// only cancel unpaid orders.
		if ord.Status != dbgen.OrderStatusPENDINGPAYMENT {
			return errOrderNotCancellable
		}
		if _, err := qtx.UpdateOrderStatusIfAllowed(ctx, dbgen.UpdateOrderStatusIfAllowedParams{ID: ord.ID, Status: dbgen.OrderStatusCANCELLED}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errOrderNotCancellable
			}
			return err
		}
		if err := expirePendingPayments(ctx, qtx, ord.ID, "customer"); err != nil {
			return err
		}
		if _, err := reservation.ReleaseOrder(ctx, qtx, ord.ID, dbgen.InventoryReservationStatusRELEASED); err != nil {
			return err
		}
		if canceled, err = recordCanceled(ctx, h.Events, qtx, ord, "customer"); err != nil {
			return err
		}
		if unreviewed, err = recordUnreviewedProof(ctx, h.Events, qtx, ord); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	switch {
	case errors.Is(err, errOrderNotFound):
		common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "order not found", nil)
		return
	case errors.Is(err, errOrderNotCancellable):
		common.JSONError(w, http.StatusBadRequest, "INVALID_STATE", "only pending orders can be canceled", nil)
		return
	case err != nil:
		common.WriteError(w, r, err, "cancel order")
		return
	}
	if h.Alerts != nil {
		// Released stock may re-arm back-in-stock alerts.
		h.Alerts.Kick()
	}
	evs := []dbgen.DomainEvent{canceled}
	if unreviewed.ID.Valid {
		evs = append(evs, unreviewed)
		zerolog.Ctx(r.Context()).Warn().Str("order_id", cart.UUIDString(oID)).Str("tenant_id", cart.UUIDString(tID)).
			Msg("payment.proof_unreviewed: customer cancelled an order with an unconfirmed transfer proof; review the transfer and refund if received")
	}
	h.Events.DispatchLogged(r.Context(), evs...)
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"status": "cancelled"}})
}

// recordUnreviewedProof tells staff about an order that ends although the customer said
// to have paid by transfer. It records nothing for an order without a proof. The payload
// is that of the checkout-expiry job, and as there it names no mail address.
func recordUnreviewedProof(ctx context.Context, bus *events.Bus, q *dbgen.Queries, ord dbgen.Order) (dbgen.DomainEvent, error) {
	if bus == nil {
		return dbgen.DomainEvent{}, nil
	}
	proofs, err := q.SummarizePaymentProofs(ctx, ord.ID)
	if err != nil || proofs.Count == 0 {
		return dbgen.DomainEvent{}, err
	}
	payload := map[string]any{
		"orderId": cart.UUIDString(ord.ID), "tenantId": cart.UUIDString(ord.TenantID), "userId": cart.UUIDString(ord.UserID),
		"status": string(dbgen.OrderStatusCANCELLED), "source": "customer",
		"firstProofAt": proofs.FirstAt.Time.UTC().Format(time.RFC3339), "proofCount": proofs.Count,
	}
	if ord.OrderNumber.Valid {
		payload["orderNumber"] = ord.OrderNumber.String
	}
	return bus.Record(ctx, q, ord.TenantID, events.TopicPaymentProofUnreviewed, ord.ID, payload)
}

// recordCanceled stores order.canceled in the transaction that cancels the order.
func recordCanceled(ctx context.Context, bus *events.Bus, q *dbgen.Queries, ord dbgen.Order, source string) (dbgen.DomainEvent, error) {
	if bus == nil {
		return dbgen.DomainEvent{}, nil
	}
	payload := map[string]any{
		"orderId":  cart.UUIDString(ord.ID),
		"tenantId": cart.UUIDString(ord.TenantID),
		"status":   string(dbgen.OrderStatusCANCELLED),
		"source":   source,
	}
	if err := events.AddCustomer(ctx, q, payload, ord.UserID); err != nil {
		return dbgen.DomainEvent{}, err
	}
	if source == "customer" {
		// Whoever cancels an order knows it. Another person may own an address that was never
		// confirmed.
		if user, err := q.GetUserByID(ctx, ord.UserID); err == nil && !user.EmailVerifiedAt.Valid {
			delete(payload, "email")
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return dbgen.DomainEvent{}, fmt.Errorf("load customer: %w", err)
		}
	}
	return bus.Record(ctx, q, ord.TenantID, events.TopicOrderCanceled, ord.ID, payload)
}

// shippingService is the service of the courier the customer chose, such as "REG".
func shippingService(option []byte) string {
	var chosen struct {
		Service string `json:"service"`
	}
	_ = json.Unmarshal(option, &chosen) // absent on old orders
	return chosen.Service
}

func buildStatusHistory(ord dbgen.Order, currentStatus string) []map[string]any {
	history := []map[string]any{
		{"status": "pending_payment", "timestamp": ord.CreatedAt},
	}
	if currentStatus == "cancelled" {
		history = append(history, map[string]any{"status": "cancelled", "timestamp": ord.UpdatedAt})
		return history
	}
	if currentStatus != "pending_payment" {
		history = append(history, map[string]any{"status": currentStatus, "timestamp": ord.UpdatedAt})
	}
	return history
}

func nullableText(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	s := t.String
	return &s
}

func textOrEmpty(t pgtype.Text) string {
	if !t.Valid {
		return ""
	}
	return t.String
}

func jsonValue(b []byte, valid bool) any {
	if !valid || len(b) == 0 {
		return nil
	}
	clone := make([]byte, len(b))
	copy(clone, b)
	return json.RawMessage(clone)
}
