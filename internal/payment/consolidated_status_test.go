package payment

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/obs"
)

type statusStubQueries struct {
	payment    dbgen.Payment
	paymentErr error
	order      dbgen.Order
	reversed   []dbgen.ListReversedPaymentsRow
}

func (q statusStubQueries) ListCapturedPayments(context.Context, pgtype.UUID) ([]pgtype.UUID, error) {
	return []pgtype.UUID{q.payment.ID}, nil
}

func (q statusStubQueries) ListReversedPayments(context.Context, []pgtype.UUID) ([]dbgen.ListReversedPaymentsRow, error) {
	return q.reversed, nil
}

func (q statusStubQueries) GetCurrentPaymentByOrder(context.Context, pgtype.UUID) (dbgen.Payment, error) {
	return q.payment, q.paymentErr
}

func (q statusStubQueries) GetOrderByID(context.Context, pgtype.UUID) (dbgen.Order, error) {
	return q.order, nil
}

func TestConsolidatedStatusRefundPending(t *testing.T) {
	cases := []struct {
		name    string
		payment dbgen.PaymentStatus
		order   dbgen.OrderStatus
		want    string
	}{
		{"paid payment on cancelled order", dbgen.PaymentStatusPAID, dbgen.OrderStatusCANCELLED, StatusRefundPending},
		{"paid payment on expired order", dbgen.PaymentStatusPAID, dbgen.OrderStatusEXPIRED, StatusRefundPending},
		{"paid payment on pending order", dbgen.PaymentStatusPAID, dbgen.OrderStatusPENDINGPAYMENT, StatusRefundPending},
		{"paid payment on paid order", dbgen.PaymentStatusPAID, dbgen.OrderStatusPAID, "PAID"},
		{"paid payment on shipped order", dbgen.PaymentStatusPAID, dbgen.OrderStatusSHIPPED, "PAID"},
		{"paid payment on delivered order", dbgen.PaymentStatusPAID, dbgen.OrderStatusDELIVERED, "PAID"},
		{"pending payment", dbgen.PaymentStatusPENDING, dbgen.OrderStatusPENDINGPAYMENT, "PENDING"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := statusStubQueries{payment: dbgen.Payment{Status: tc.payment}, order: dbgen.Order{Status: tc.order}}
			got, err := consolidatedStatus(context.Background(), q, pgtype.UUID{Valid: true})
			if err != nil || got != tc.want {
				t.Fatalf("status = %q err=%v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestConsolidatedStatusOfAPaymentTakenBack(t *testing.T) {
	q := statusStubQueries{payment: dbgen.Payment{Status: dbgen.PaymentStatusPAID}, order: dbgen.Order{Status: dbgen.OrderStatusCANCELLED}, reversed: []dbgen.ListReversedPaymentsRow{{}}}
	got, err := consolidatedStatus(context.Background(), q, pgtype.UUID{Valid: true})
	if err != nil || got != "REFUNDED" {
		t.Fatalf("status = %q err=%v", got, err)
	}
}

// The reasons are label values of an alerting metric: pin their spelling.
func TestRefundNeededReasons(t *testing.T) {
	want := []string{"order_not_payable", "order_cancelled", "refund_failed"}
	if !slices.Equal(obs.RefundNeededReasons, want) {
		t.Fatalf("obs.RefundNeededReasons = %v, want %v", obs.RefundNeededReasons, want)
	}
}

func pgUUID() pgtype.UUID { return pgtype.UUID{Bytes: uuid.New(), Valid: true} }
