package shipping

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// Handler exposes HTTP endpoints for shipment creation and retrieval.
type Handler struct {
	Svc *Service
	Q   *dbgen.Queries
}

// GetByOrder returns shipment metadata and tracking events for the authenticated user.
func (h *Handler) GetByOrder(w http.ResponseWriter, r *http.Request) {
	if h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "shipment queries not configured", nil)
		return
	}
	userID, ok := common.UserUUID(r)
	if !ok {
		common.JSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		common.JSONError(w, http.StatusBadRequest, "MISSING_TENANT", "tenant is required", nil)
		return
	}
	orderID, ok := common.ParseUUID(chi.URLParam(r, "orderId"))
	if !ok {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid order id", nil)
		return
	}
	order, err := h.Q.GetOrderByIDForUser(r.Context(), dbgen.GetOrderByIDForUserParams{ID: orderID, UserID: userID, TenantID: tenantID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "order not found", nil)
			return
		}
		common.WriteError(w, r, err, "load order")
		return
	}
	shipment, err := h.Q.GetShipmentByOrder(r.Context(), order.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "shipment not found", nil)
			return
		}
		common.WriteError(w, r, err, "load shipment")
		return
	}
	events, err := h.Q.ListShipmentEvents(r.Context(), shipment.ID)
	if err != nil {
		common.WriteError(w, r, err, "load shipment events")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": newTrackingView(order, shipment, events)})
}

type createShipmentRequest struct {
	Courier        string `json:"courier"`
	TrackingNumber string `json:"trackingNumber"`
}

// AdminCreate allows administrators to register courier and tracking data for an order.
func (h *Handler) AdminCreate(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "shipment service not configured", nil)
		return
	}
	oID, ok := common.ParseUUID(chi.URLParam(r, "id"))
	if !ok {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid order id", nil)
		return
	}
	var req createShipmentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid payload", nil)
		return
	}
	tID, ok := common.TenantUUID(r)
	if !ok {
		common.JSONError(w, http.StatusBadRequest, "MISSING_TENANT", "tenant is required", nil)
		return
	}
	shipment, err := h.Svc.Create(r.Context(), tID, oID, req.Courier, req.TrackingNumber)
	if err != nil {
		switch {
		case errors.Is(err, ErrOrderNotEligible):
			common.JSONError(w, http.StatusConflict, "INVALID_STATE", "order status does not allow creating a shipment", nil)
			return
		case errors.Is(err, ErrShipmentAlreadyExists):
			common.JSONError(w, http.StatusConflict, "ALREADY_EXISTS", "shipment already exists for order", nil)
			return
		case errors.Is(err, pgx.ErrNoRows):
			common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "order not found", nil)
			return
		default:
			common.WriteError(w, r, err, "create shipment")
			return
		}
	}
	common.JSON(w, http.StatusCreated, map[string]any{
		"data": map[string]any{
			"id":             uuidString(shipment.ID),
			"orderId":        uuidString(shipment.OrderID),
			"status":         shipment.Status,
			"courier":        nullableText(shipment.Courier),
			"trackingNumber": nullableText(shipment.TrackingNumber),
			"lastStatus":     resolveStatus(shipment.Status, shipment.LastStatus),
			"lastEventAt":    nullableTime(shipment.LastEventAt),
			"events":         []any{},
		},
	})
}

func resolveStatus(status dbgen.ShipmentStatus, lastStatus dbgen.NullShipmentStatus) dbgen.ShipmentStatus {
	if lastStatus.Valid {
		return lastStatus.ShipmentStatus
	}
	return status
}

func nullableText(v pgtype.Text) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}

func nullableTime(v pgtype.Timestamptz) *time.Time {
	if !v.Valid {
		return nil
	}
	return &v.Time
}
