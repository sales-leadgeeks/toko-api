package shipping

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

func TestTrackingView(t *testing.T) {
	at := func(day int) pgtype.Timestamptz {
		return pgtype.Timestamptz{Time: time.Date(2026, 12, day, 8, 0, 0, 0, time.UTC), Valid: true}
	}
	order := dbgen.Order{ShippingOption: []byte(`{"service":"REG","etd":"2-3 HARI"}`), UpdatedAt: at(1)}
	shipment := dbgen.GetShipmentByOrderRow{
		Status: dbgen.ShipmentStatusSHIPPED, Courier: pgtype.Text{String: "jne", Valid: true},
		LastStatus: dbgen.NullShipmentStatus{ShipmentStatus: dbgen.ShipmentStatusOUTFORDELIVERY, Valid: true},
	}
	events := []dbgen.ShipmentEvent{
		{Status: dbgen.ShipmentStatusPICKED, OccurredAt: at(2), Location: pgtype.Text{String: "Jakarta", Valid: true}},
		{Status: dbgen.ShipmentStatusOUTFORDELIVERY, OccurredAt: at(4)},
	}
	v := newTrackingView(order, shipment, events)
	if v.Status != "on_delivery" || v.StatusLabel == "" || v.Service != "REG" || !v.ShippedAt.Equal(at(2).Time) {
		t.Fatalf("view = %+v", v)
	}
	if v.EstimatedDelivery == nil || !v.EstimatedDelivery.Equal(at(5).Time) {
		t.Fatalf("estimated delivery = %v, want day 5", v.EstimatedDelivery)
	}
	if len(v.Tracking) != 2 || v.Tracking[0].Status != "picked_up" || v.Tracking[0].Location != "Jakarta" || v.Tracking[1].Location != "" {
		t.Fatalf("tracking = %+v", v.Tracking)
	}

	// A shipment without events or shipping option is still complete.
	bare, _ := json.Marshal(newTrackingView(dbgen.Order{UpdatedAt: at(1)}, dbgen.GetShipmentByOrderRow{Status: dbgen.ShipmentStatusPENDING}, nil))
	want := `{"orderId":"","trackingNumber":"","courier":"","service":"","status":"pending","statusLabel":"Menunggu Pengiriman","shippedAt":"2026-12-01T08:00:00Z","tracking":[]}`
	if string(bare) != want {
		t.Fatalf("bare = %s", bare)
	}
}
