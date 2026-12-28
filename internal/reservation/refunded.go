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

// MoneyIsGone tells whether err is the refusal of Paid.
func MoneyIsGone(err error) bool {
	var app *common.AppError
	return errors.As(err, &app) && (app.Code == "ORDER_REFUNDED" || app.Code == "PAYMENT_REVERSED")
}
