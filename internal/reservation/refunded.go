package reservation

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
)

// NotRefunded returns an error when everything the customer paid for an order was
// returned. Such an order must not be packed; cancelling it returns its stock.
func NotRefunded(ctx context.Context, q interface {
	IsOrderRefunded(ctx context.Context, orderID pgtype.UUID) (bool, error)
}, orderID pgtype.UUID) error {
	refunded, err := q.IsOrderRefunded(ctx, orderID)
	if err != nil {
		return fmt.Errorf("look for a refund: %w", err)
	}
	if refunded {
		return common.NewAppError("ORDER_REFUNDED", "this order was refunded in full; cancel it to return its stock. If the customer paid twice, the second payment is in the list of refunds", http.StatusConflict, nil)
	}
	return nil
}
