package shipping

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/reservation"
)

var (
	// ErrShipmentAlreadyExists is returned when a shipment has been created previously.
	ErrShipmentAlreadyExists = errors.New("shipment already exists for order")
	// ErrOrderNotEligible is returned when the order cannot be transitioned into a shippable state.
	ErrOrderNotEligible = errors.New("order status does not allow creating a shipment")
	// ErrInvalidShipmentTransition is returned when a shipment status transition would break the state machine.
	ErrInvalidShipmentTransition = errors.New("invalid shipment status transition")
)

type queryProvider interface {
	GetOrderByID(ctx context.Context, id pgtype.UUID) (dbgen.Order, error)
	GetOrderByTenant(ctx context.Context, arg dbgen.GetOrderByTenantParams) (dbgen.GetOrderByTenantRow, error)
	GetShipmentByOrder(ctx context.Context, orderID pgtype.UUID) (dbgen.GetShipmentByOrderRow, error)
	IsOrderRefunded(ctx context.Context, orderID pgtype.UUID) (bool, error)
	CreateShipment(ctx context.Context, arg dbgen.CreateShipmentParams) (dbgen.CreateShipmentRow, error)
	UpdateOrderStatusIfAllowed(ctx context.Context, arg dbgen.UpdateOrderStatusIfAllowedParams) (pgtype.UUID, error)
	InsertShipmentEvent(ctx context.Context, arg dbgen.InsertShipmentEventParams) (dbgen.ShipmentEvent, error)
	UpdateShipmentStatus(ctx context.Context, arg dbgen.UpdateShipmentStatusParams) (pgtype.UUID, error)
	GetOrderStatus(ctx context.Context, id pgtype.UUID) (dbgen.OrderStatus, error)
	GetUserByID(ctx context.Context, id pgtype.UUID) (dbgen.GetUserByIDRow, error)
}

// Service coordinates shipment creation, tracking updates and notifications.
type Service struct {
	Q queryProvider
	// Pool, when set, makes every change of a shipment and its order one transaction.
	Pool     *pgxpool.Pool
	Provider Provider
	// Events announce the shipment; customers get their mail from them.
	Events *events.Bus
}

// Create initialises a shipment for the provided order and records courier
// metadata. The order must belong to tenantID; an order of another tenant is
// reported as pgx.ErrNoRows, exactly like a missing one.
func (s *Service) Create(ctx context.Context, tenantID, orderID pgtype.UUID, courier, tracking string) (dbgen.Shipment, error) {
	if s.Q == nil {
		return dbgen.Shipment{}, errors.New("shipment queries not configured")
	}
	if !tenantID.Valid {
		return dbgen.Shipment{}, errors.New("tenant is required")
	}
	if s.Pool == nil {
		return create(ctx, s.Q, tenantID, orderID, courier, tracking)
	}
	var shipment dbgen.Shipment
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		// Two requests for one order would both find it without a shipment.
		if _, err := q.GetOrderByIDForUpdate(ctx, orderID); err != nil {
			return fmt.Errorf("lock order: %w", err)
		}
		var err error
		shipment, err = create(ctx, q, tenantID, orderID, courier, tracking)
		return err
	})
	return shipment, err
}

func create(ctx context.Context, q queryProvider, tenantID, orderID pgtype.UUID, courier, tracking string) (dbgen.Shipment, error) {
	// Ensure the order exists in this tenant and is in a state that can
	// transition to PACKED.
	order, err := q.GetOrderByTenant(ctx, dbgen.GetOrderByTenantParams{TenantID: tenantID, ID: orderID})
	if err != nil {
		return dbgen.Shipment{}, fmt.Errorf("load order: %w", err)
	}
	if order.Status != dbgen.OrderStatusPAID && order.Status != dbgen.OrderStatusPACKED {
		return dbgen.Shipment{}, ErrOrderNotEligible
	}
	if err := reservation.NotRefunded(ctx, q, orderID); err != nil {
		return dbgen.Shipment{}, err
	}
	if _, err := q.GetShipmentByOrder(ctx, orderID); err == nil {
		return dbgen.Shipment{}, ErrShipmentAlreadyExists
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return dbgen.Shipment{}, err
	}
	row, err := q.CreateShipment(ctx, dbgen.CreateShipmentParams{
		OrderID:        orderID,
		Courier:        optionalText(courier),
		TrackingNumber: optionalText(tracking),
	})
	if err != nil {
		return dbgen.Shipment{}, err
	}
	shipment := dbgen.Shipment{
		ID:             row.ID,
		OrderID:        row.OrderID,
		Status:         row.Status,
		Courier:        row.Courier,
		TrackingNumber: row.TrackingNumber,
		History:        row.History,
		LastStatus:     row.LastStatus,
		LastEventAt:    row.LastEventAt,
	}
	// Transition order into PACKED when shipment is created.
	_, updateErr := q.UpdateOrderStatusIfAllowed(ctx, dbgen.UpdateOrderStatusIfAllowedParams{
		ID:     orderID,
		Status: dbgen.OrderStatusPACKED,
	})
	if updateErr != nil && !errors.Is(updateErr, pgx.ErrNoRows) {
		return shipment, updateErr
	}
	return shipment, nil
}

// AppendOptions tunes AppendEventOpts.
type AppendOptions struct {
	// Silent records the event, the shipment status and the order status but
	// emits no domain event, so the customer gets no mail. The tracking job uses
	// it for carrier events that are already old (historical backlog).
	Silent bool
	// RequireForward rejects a status equal to the shipment's current one
	// with ErrInvalidShipmentTransition, so a repeated poll of the same
	// carrier event does not insert a duplicate event or notify twice.
	RequireForward bool
}

// AppendEvent records a tracking event, updates the shipment state machine and synchronises the order status.
func (s *Service) AppendEvent(ctx context.Context, orderID pgtype.UUID, status dbgen.ShipmentStatus, description, location *string, occurredAt *time.Time, payload []byte) (dbgen.ShipmentEvent, dbgen.Shipment, error) {
	return s.AppendEventOpts(ctx, orderID, status, description, location, occurredAt, payload, AppendOptions{})
}

// AppendEventOpts is AppendEvent with options. The event, the shipment, the order and
// the domain event change together or not at all.
func (s *Service) AppendEventOpts(ctx context.Context, orderID pgtype.UUID, status dbgen.ShipmentStatus, description, location *string, occurredAt *time.Time, payload []byte, opts AppendOptions) (dbgen.ShipmentEvent, dbgen.Shipment, error) {
	if s.Q == nil {
		return dbgen.ShipmentEvent{}, dbgen.Shipment{}, errors.New("shipment queries not configured")
	}
	arg := dbgen.InsertShipmentEventParams{
		Status:      status,
		Description: optionalNullableText(description),
		Location:    optionalNullableText(location),
		OccurredAt:  optionalTime(occurredAt),
		RawPayload:  payload,
	}
	var event dbgen.ShipmentEvent
	var shipment dbgen.Shipment
	var announced dbgen.DomainEvent
	run := func(q queryProvider, store events.Inserter) error {
		var err error
		var moved bool
		if event, shipment, moved, err = s.appendEvent(ctx, q, orderID, arg, opts); err != nil || opts.Silent || !moved {
			return err // one more scan on the same leg is no news
		}
		announced, err = s.record(ctx, q, store, orderID, shipment.ID, status, payload)
		return err
	}
	var err error
	if s.Pool == nil {
		var store events.Inserter
		if s.Events != nil {
			store = s.Events.Store
		}
		err = run(s.Q, store)
	} else {
		err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			q := dbgen.New(tx)
			if _, err := q.GetOrderByIDForUpdate(ctx, orderID); err != nil {
				return fmt.Errorf("lock order: %w", err)
			}
			return run(q, q)
		})
	}
	if err != nil {
		return dbgen.ShipmentEvent{}, dbgen.Shipment{}, err
	}
	s.Events.DispatchLogged(ctx, announced)
	return event, shipment, nil
}

func (s *Service) appendEvent(ctx context.Context, q queryProvider, orderID pgtype.UUID, arg dbgen.InsertShipmentEventParams, opts AppendOptions) (ev dbgen.ShipmentEvent, updated dbgen.Shipment, moved bool, err error) {
	row, err := q.GetShipmentByOrder(ctx, orderID)
	if err != nil {
		return ev, updated, false, err
	}
	shipment := dbgen.Shipment{
		ID:             row.ID,
		OrderID:        row.OrderID,
		Status:         row.Status,
		Courier:        row.Courier,
		TrackingNumber: row.TrackingNumber,
		History:        row.History,
		LastStatus:     row.LastStatus,
		LastEventAt:    row.LastEventAt,
	}
	current := shipment.Status
	if shipment.LastStatus.Valid {
		current = shipment.LastStatus.ShipmentStatus
	}
	if !allowedShipmentTransition(current, arg.Status) || (opts.RequireForward && current == arg.Status) {
		return ev, updated, false, ErrInvalidShipmentTransition
	}
	arg.ShipmentID = shipment.ID
	event, err := q.InsertShipmentEvent(ctx, arg)
	if err != nil {
		return event, shipment, false, fmt.Errorf("insert shipment event: %w", err)
	}
	if _, err := q.UpdateShipmentStatus(ctx, dbgen.UpdateShipmentStatusParams{ID: shipment.ID, Status: arg.Status}); err != nil {
		return event, shipment, false, fmt.Errorf("update shipment: %w", err)
	}
	shipment.Status = arg.Status
	shipment.LastStatus = dbgen.NullShipmentStatus{ShipmentStatus: arg.Status, Valid: true}
	shipment.LastEventAt = event.OccurredAt
	if arg.OccurredAt.Valid {
		shipment.LastEventAt = arg.OccurredAt
	}
	return event, shipment, current != arg.Status, syncOrderStatus(ctx, q, orderID, arg.Status)
}

func syncOrderStatus(ctx context.Context, q queryProvider, orderID pgtype.UUID, status dbgen.ShipmentStatus) error {
	target, ok := shipmentToOrderStatus(status)
	if !ok {
		return nil
	}
	current, err := q.GetOrderStatus(ctx, orderID)
	if err != nil {
		return err
	}
	// A cancelled order must never be advanced by a late carrier webhook. The
	// rank of CANCELLED sits outside the fulfilment sequence, so compare it
	// explicitly rather than through the monotonic rank.
	if current == dbgen.OrderStatusCANCELLED || current == dbgen.OrderStatusEXPIRED {
		return nil
	}
	if orderStatusRank(current) >= orderStatusRank(target) {
		return nil
	}
	// The status guard only allows single forward steps, while carriers can
	// jump (e.g. SHIPPED straight to DELIVERED). Walk the fulfilment sequence
	// one guarded step at a time; stop at the first rejected step.
	for orderStatusRank(current) < orderStatusRank(target) {
		next, ok := nextFulfilmentStatus(current)
		if !ok {
			return nil
		}
		if _, err := q.UpdateOrderStatusIfAllowed(ctx, dbgen.UpdateOrderStatusIfAllowedParams{ID: orderID, Status: next}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		current = next
	}
	return nil
}

// nextFulfilmentStatus is the single forward step the status guard allows
// from a shipped-or-later order status.
func nextFulfilmentStatus(status dbgen.OrderStatus) (dbgen.OrderStatus, bool) {
	switch status {
	case dbgen.OrderStatusPACKED:
		return dbgen.OrderStatusSHIPPED, true
	case dbgen.OrderStatusSHIPPED:
		return dbgen.OrderStatusOUTFORDELIVERY, true
	case dbgen.OrderStatusOUTFORDELIVERY:
		return dbgen.OrderStatusDELIVERED, true
	}
	return "", false
}

// record stores the domain event of a new shipment status under the order's tenant.
// Carrier callbacks and the tracking job do not run under it.
func (s *Service) record(ctx context.Context, q queryProvider, store events.Inserter, orderID, shipmentID pgtype.UUID, status dbgen.ShipmentStatus, raw []byte) (dbgen.DomainEvent, error) {
	topic, ok := shipmentTopic(status)
	if s.Events == nil || !ok {
		return dbgen.DomainEvent{}, nil
	}
	data := map[string]any{
		"orderId":    uuidString(orderID),
		"shipmentId": uuidString(shipmentID),
		"status":     string(status),
	}
	var parsed any
	if len(raw) > 0 && json.Unmarshal(raw, &parsed) == nil {
		data["payload"] = parsed
	}
	order, err := q.GetOrderByID(ctx, orderID)
	if err != nil {
		return dbgen.DomainEvent{}, fmt.Errorf("load order: %w", err)
	}
	if order.Status == dbgen.OrderStatusCANCELLED {
		// The scan is kept, but nobody writes to the customer about a parcel of an order
		// that was cancelled.
		zerolog.Ctx(ctx).Warn().Str("order_id", uuidString(orderID)).Str("status", string(status)).Msg("shipping: the parcel of a cancelled order moves; stop it or take it back")
		return dbgen.DomainEvent{}, nil
	}
	if err := events.AddCustomer(ctx, q, data, order.UserID); err != nil {
		return dbgen.DomainEvent{}, err
	}
	return s.Events.Record(ctx, store, order.TenantID, topic, shipmentID, data)
}

func shipmentTopic(status dbgen.ShipmentStatus) (string, bool) {
	switch status {
	case dbgen.ShipmentStatusSHIPPED:
		return events.TopicShipmentShipped, true
	case dbgen.ShipmentStatusOUTFORDELIVERY:
		return events.TopicShipmentOutForDelivery, true
	case dbgen.ShipmentStatusDELIVERED:
		return events.TopicShipmentDelivered, true
	default:
		return "", false
	}
}

// shipmentRank orders the way of a parcel. Couriers leave steps out, so a shipment may
// move forward by more than one, but never back.
var shipmentRank = map[dbgen.ShipmentStatus]int{
	dbgen.ShipmentStatusPENDING:        0,
	dbgen.ShipmentStatusPICKED:         1,
	dbgen.ShipmentStatusSHIPPED:        2,
	dbgen.ShipmentStatusINTRANSIT:      2,
	dbgen.ShipmentStatusOUTFORDELIVERY: 3,
	dbgen.ShipmentStatusDELIVERED:      4,
}

func allowedShipmentTransition(current, next dbgen.ShipmentStatus) bool {
	from, known := shipmentRank[current]
	to, valid := shipmentRank[next]
	return known && valid && to >= from
}

var orderToShipment = map[dbgen.OrderStatus]dbgen.ShipmentStatus{
	dbgen.OrderStatusSHIPPED:        dbgen.ShipmentStatusSHIPPED,
	dbgen.OrderStatusOUTFORDELIVERY: dbgen.ShipmentStatusOUTFORDELIVERY,
	dbgen.OrderStatusDELIVERED:      dbgen.ShipmentStatusDELIVERED,
}

// Advance moves the shipment of an order when staff move the order, so that the
// customer is told and later courier callbacks fit. It reports false for an order
// without a shipment.
func (s *Service) Advance(ctx context.Context, orderID pgtype.UUID, to dbgen.OrderStatus) (bool, error) {
	status, ok := orderToShipment[to]
	if !ok {
		return false, nil
	}
	_, _, err := s.AppendEvent(ctx, orderID, status, nil, nil, nil, []byte(`{"source":"admin"}`))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case errors.Is(err, ErrInvalidShipmentTransition):
		return false, common.NewAppError("INVALID_STATE", "the shipment is further along already", http.StatusConflict, err)
	}
	return err == nil, err
}

func shipmentToOrderStatus(status dbgen.ShipmentStatus) (dbgen.OrderStatus, bool) {
	switch status {
	case dbgen.ShipmentStatusSHIPPED:
		return dbgen.OrderStatusSHIPPED, true
	case dbgen.ShipmentStatusOUTFORDELIVERY:
		return dbgen.OrderStatusOUTFORDELIVERY, true
	case dbgen.ShipmentStatusDELIVERED:
		return dbgen.OrderStatusDELIVERED, true
	}
	return "", false
}

func orderStatusRank(status dbgen.OrderStatus) int {
	switch status {
	case dbgen.OrderStatusPENDINGPAYMENT:
		return 0
	case dbgen.OrderStatusPAID:
		return 1
	case dbgen.OrderStatusPACKED:
		return 2
	case dbgen.OrderStatusSHIPPED:
		return 3
	case dbgen.OrderStatusOUTFORDELIVERY:
		return 4
	case dbgen.OrderStatusDELIVERED:
		return 5
	case dbgen.OrderStatusCANCELLED, dbgen.OrderStatusEXPIRED:
		// Cancellation (and expiry) is terminal and off the fulfilment sequence. Callers must
		// special-case it instead of relying on this rank.
		return -1
	default:
		return -2
	}
}

func optionalText(value string) pgtype.Text {
	if value == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: value, Valid: true}
}

func optionalNullableText(value *string) pgtype.Text {
	if value == nil || *value == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *value, Valid: true}
}

func optionalTime(value *time.Time) pgtype.Timestamptz {
	if value == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *value, Valid: true}
}
