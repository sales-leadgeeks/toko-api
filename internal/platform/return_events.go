package platform

import (
	"context"
	"fmt"
	"maps"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/cart"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
)

// returnTopics are the statuses staff may give a return, and the event of each.
var returnTopics = map[string]string{
	"APPROVED":  events.TopicReturnApproved,
	"REJECTED":  events.TopicReturnRejected,
	"RECEIVED":  events.TopicReturnReceived,
	"CANCELLED": events.TopicReturnCanceled,
}

// recordReturn stores the event for a change of a return in the transaction of that
// change. The customer's id and address are added when the return still has a customer.
func (h *Handler) recordReturn(ctx context.Context, tx pgx.Tx, tenantID, returnID pgtype.UUID, topic, status string, extra map[string]any) (dbgen.DomainEvent, error) {
	if h.Events == nil {
		return dbgen.DomainEvent{}, nil
	}
	var orderID, userID pgtype.UUID
	var orderNumber, email pgtype.Text
	if err := tx.QueryRow(ctx, `SELECT o.id, o.order_number, u.id, u.email::text
	    FROM returns r JOIN orders o ON o.id=r.order_id AND o.tenant_id=r.tenant_id LEFT JOIN users u ON u.id=r.user_id
	   WHERE r.id=$1 AND r.tenant_id=$2`, returnID, tenantID).Scan(&orderID, &orderNumber, &userID, &email); err != nil {
		return dbgen.DomainEvent{}, fmt.Errorf("load return: %w", err)
	}
	payload := map[string]any{
		"returnId": cart.UUIDString(returnID),
		"orderId":  cart.UUIDString(orderID),
		"tenantId": cart.UUIDString(tenantID),
		"status":   status,
	}
	if orderNumber.Valid {
		payload["orderNumber"] = orderNumber.String
	}
	if userID.Valid {
		payload["userId"] = cart.UUIDString(userID)
		payload["email"] = email.String
	}
	maps.Copy(payload, extra)
	return h.Events.Record(ctx, dbgen.New(tx), tenantID, topic, orderID, payload)
}
