package reservation

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
)

// PaymentQueries tell what became of the money of an order.
type PaymentQueries interface {
	IsOrderRefunded(ctx context.Context, orderID pgtype.UUID) (bool, error)
	ListReversedOrders(ctx context.Context, ids []pgtype.UUID) ([]pgtype.UUID, error)
}

// Paid returns an error when the store has nothing of what the customer paid for an order:
// it was returned, or the provider took it back. Such an order must not be packed or sent;
// cancelling it returns its stock.
func Paid(ctx context.Context, q PaymentQueries, orderID pgtype.UUID) error {
	refunded, err := q.IsOrderRefunded(ctx, orderID)
	if err != nil {
		return fmt.Errorf("look for a refund: %w", err)
	}
	if refunded {
		return common.NewAppError("ORDER_REFUNDED", "this order was refunded in full; cancel it to return its stock. If the customer paid twice, the second payment is in the list of refunds", http.StatusConflict, nil)
	}
	reversed, err := q.ListReversedOrders(ctx, []pgtype.UUID{orderID})
	if err != nil {
		return fmt.Errorf("look for a reversed payment: %w", err)
	}
	if len(reversed) > 0 {
		return common.NewAppError("PAYMENT_REVERSED", "the payment provider took the payment of this order back; do not send it, cancel the order", http.StatusConflict, nil)
	}
	return nil
}

// Sendable is Paid for an order that is packed or sent now: while the outcome of a refund is
// open, the customer could end up with the money and the goods.
func Sendable(ctx context.Context, q SendQueries, orderID pgtype.UUID) error {
	if err := Paid(ctx, q, orderID); err != nil {
		return err
	}
	open, err := q.HasOpenRefund(ctx, orderID)
	if err != nil {
		return fmt.Errorf("look for an open refund: %w", err)
	}
	if open {
		return common.NewAppError("REFUND_IN_PROGRESS", "a refund of this order is not finished; repeat it on the return, or reject the return, before the order is sent", http.StatusConflict, nil)
	}
	return nil
}

// SendQueries is what Sendable asks.
type SendQueries interface {
	PaymentQueries
	HasOpenRefund(ctx context.Context, orderID pgtype.UUID) (bool, error)
}

// MoneyIsGone tells whether err is the refusal of Paid.
func MoneyIsGone(err error) bool {
	var app *common.AppError
	return errors.As(err, &app) && (app.Code == "ORDER_REFUNDED" || app.Code == "PAYMENT_REVERSED")
}
