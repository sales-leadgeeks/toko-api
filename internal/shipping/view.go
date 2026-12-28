package shipping

import (
	"encoding/json"
	"regexp"
	"strconv"
	"time"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// TrackingView is what a customer sees of a shipment (GET
// /orders/{orderId}/shipment). It is always complete: text that is not known yet
// is empty, never null.
type TrackingView struct {
	OrderID        string `json:"orderId"`
	TrackingNumber string `json:"trackingNumber"`
	Courier        string `json:"courier"`
	Service        string `json:"service"`
	Status         string `json:"status"`
	StatusLabel    string `json:"statusLabel"`
	// EstimatedDelivery is the latest day the courier promised; left out when the
	// quote had no delivery time.
	EstimatedDelivery *time.Time      `json:"estimatedDelivery,omitempty"`
	ShippedAt         time.Time       `json:"shippedAt"`
	Tracking          []TrackingEvent `json:"tracking"`
}

// TrackingEvent is one step of the journey, oldest first.
type TrackingEvent struct {
	Timestamp   time.Time `json:"timestamp"`
	Status      string    `json:"status"`
	Location    string    `json:"location"`
	Description string    `json:"description"`
}

// customerStatus maps the stored status to the six the storefront knows.
func customerStatus(status dbgen.ShipmentStatus) (value, label string) {
	switch status {
	case dbgen.ShipmentStatusPICKED:
		return "picked_up", "Diambil Kurir"
	case dbgen.ShipmentStatusINTRANSIT, dbgen.ShipmentStatusSHIPPED:
		return "in_transit", "Dalam Perjalanan"
	case dbgen.ShipmentStatusOUTFORDELIVERY:
		return "on_delivery", "Dalam Pengiriman"
	case dbgen.ShipmentStatusDELIVERED:
		return "delivered", "Terkirim"
	case dbgen.ShipmentStatusRETURNED:
		return "failed", "Dikembalikan"
	default:
		return "pending", "Menunggu Pengiriman"
	}
}

func newTrackingView(order dbgen.Order, shipment dbgen.GetShipmentByOrderRow, events []dbgen.ShipmentEvent) TrackingView {
	var option struct {
		Service string `json:"service"`
		ETD     string `json:"etd"`
	}
	_ = json.Unmarshal(order.ShippingOption, &option) // absent on old orders
	view := TrackingView{
		OrderID:        uuidString(shipment.OrderID),
		TrackingNumber: shipment.TrackingNumber.String,
		Courier:        shipment.Courier.String,
		Service:        option.Service,
		Tracking:       make([]TrackingEvent, 0, len(events)),
	}
	view.Status, view.StatusLabel = customerStatus(furthest(resolveStatus(shipment.Status, shipment.LastStatus), order.Status))
	for _, ev := range events {
		status, _ := customerStatus(ev.Status)
		view.Tracking = append(view.Tracking, TrackingEvent{
			Timestamp: ev.OccurredAt.Time, Status: status, Location: ev.Location.String, Description: ev.Description.String,
		})
	}
	switch {
	case len(events) > 0:
		view.ShippedAt = events[0].OccurredAt.Time
	case shipment.LastEventAt.Valid:
		view.ShippedAt = shipment.LastEventAt.Time
	default:
		view.ShippedAt = order.UpdatedAt.Time
	}
	if days, ok := lastDay(option.ETD); ok {
		at := view.ShippedAt.AddDate(0, 0, days)
		view.EstimatedDelivery = &at
	}
	return view
}

// furthest is the status of the shipment, or that of the order when staff moved only the
// order.
func furthest(shipment dbgen.ShipmentStatus, order dbgen.OrderStatus) dbgen.ShipmentStatus {
	byOrder, ok := orderToShipment[order]
	if from, known := shipmentRank[shipment]; ok && known && shipmentRank[byOrder] > from {
		return byOrder
	}
	return shipment
}

var numbers = regexp.MustCompile(`\d+`)

// lastDay reads the upper bound of a courier's delivery time, such as "2-3" or
// "1-2 HARI".
func lastDay(etd string) (int, bool) {
	found := numbers.FindAllString(etd, -1)
	if len(found) == 0 {
		return 0, false
	}
	days, err := strconv.Atoi(found[len(found)-1])
	return days, err == nil && days <= 90
}
