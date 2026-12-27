package platform

import (
	"context"
	"maps"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/events"
)

// returnTopics are the statuses staff may give a return, and the event of each.
var returnTopics = map[string]string{
	"APPROVED":  events.TopicReturnApproved,
	"REJECTED":  events.TopicReturnRejected,
	"RECEIVED":  events.TopicReturnReceived,
	"CANCELLED": events.TopicReturnCanceled,
}

// returnEventTimeout bounds the lookup of the customer.
const returnEventTimeout = 5 * time.Second

// emitReturn announces a change of a return once it is durable. The customer's id
// and address are added when the return still has a customer.
func (h *Handler) emitReturn(ctx context.Context, tenantID, returnID pgtype.UUID, topic, status string, extra map[string]any) {
	if h.Events == nil {
		return
	}
	// The change is committed: a client that hangs up now must not cost the mail.
	lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), returnEventTimeout)
	defer cancel()
	var orderID, userID pgtype.UUID
	var orderNumber, email pgtype.Text
	if err := h.Pool.QueryRow(lookup, `SELECT o.id, o.order_number, u.id, u.email::text
	    FROM returns r JOIN orders o ON o.id=r.order_id AND o.tenant_id=r.tenant_id LEFT JOIN users u ON u.id=r.user_id
	   WHERE r.id=$1 AND r.tenant_id=$2`, returnID, tenantID).Scan(&orderID, &orderNumber, &userID, &email); err != nil {
		zerolog.Ctx(ctx).Error().Err(err).Str("topic", topic).Str("return_id", cart.UUIDString(returnID)).Msg("return event not emitted")
		return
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
	h.Events.EmitLogged(ctx, topic, orderID, payload)
}
