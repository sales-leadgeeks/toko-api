-- name: GetOrderStatus :one
SELECT status FROM orders WHERE id = $1;

-- The status guard. The parameter is cast explicitly: without the cast
-- PostgreSQL infers it as text from the IN lists and rejects the SET.
-- name: UpdateOrderStatusIfAllowed :one
UPDATE orders
SET status = sqlc.arg(status)::order_status,
    updated_at = now()
WHERE id = sqlc.arg(id)
  AND (
        (status = 'PENDING_PAYMENT' AND sqlc.arg(status)::order_status IN ('PAID', 'CANCELLED', 'EXPIRED')) OR
        (status = 'PAID' AND sqlc.arg(status)::order_status IN ('PACKED', 'CANCELLED')) OR
        (status = 'PACKED' AND sqlc.arg(status)::order_status = 'SHIPPED') OR
        (status = 'SHIPPED' AND sqlc.arg(status)::order_status = 'OUT_FOR_DELIVERY') OR
        (status = 'OUT_FOR_DELIVERY' AND sqlc.arg(status)::order_status = 'DELIVERED')
      )
RETURNING id;

-- name: ListReversedOrders :many
-- Those of ids for which the provider took back the payment of the goods after it was
-- captured (ListReversedPayments). A second payment for the same order does not count.
SELECT DISTINCT p.order_id FROM payments p
JOIN payment_events paid ON paid.payment_id = p.id AND paid.status = 'PAID'
JOIN payment_events back ON back.payment_id = p.id
  AND (back.status = 'FAILED' OR back.status = 'REFUNDED' AND back.payload->>'transaction_status' = 'refund'
       AND NOT EXISTS (SELECT 1 FROM refunds r WHERE r.order_id = p.order_id AND (r.payment_id = p.id OR r.payment_id IS NULL) AND r.status <> 'FAILED'
                       AND (p.status <> 'PARTIALLY_REFUNDED' OR r.settled_at IS NULL)))
  AND (back.created_at > paid.created_at
       OR back.payload->>'transaction_status' IN ('cancel', 'chargeback', 'refund') AND back.payload->>'transaction_id' = paid.payload->>'transaction_id')
WHERE p.order_id = ANY(sqlc.arg(ids)::uuid[]) AND p.status IN ('PAID', 'PARTIALLY_REFUNDED')
  AND NOT EXISTS (SELECT 1 FROM payment_events known WHERE known.payment_id = p.id AND known.status = 'PAID'
                  AND known.payload->>'transaction_id' <> back.payload->>'transaction_id')
  AND NOT EXISTS (SELECT 1 FROM payment_events e WHERE e.payment_id = p.id AND e.payload->>'event' = 'webhook.duplicate_capture');

-- name: PaymentOrigin :one
-- by_staff: staff confirmed it. is_second: the order was paid by another payment.
-- transaction_id: the try that was paid, as the provider named it.
SELECT EXISTS (SELECT 1 FROM payment_events e WHERE e.payment_id = sqlc.arg(id) AND e.status = 'PAID' AND e.payload->>'source' = 'admin')::boolean AS by_staff,
       EXISTS (SELECT 1 FROM payment_events e WHERE e.payment_id = sqlc.arg(id) AND e.payload->>'event' = 'webhook.duplicate_capture')::boolean AS is_second,
       COALESCE((SELECT e.payload->>'transaction_id' FROM payment_events e
                 WHERE e.payment_id = sqlc.arg(id) AND e.status = 'PAID' AND e.payload ? 'transaction_id' ORDER BY e.created_at DESC LIMIT 1), '')::text AS transaction_id;

-- name: IsOrderRefunded :one
-- Everything the customer paid for the goods was returned. A second payment for the same
-- order is returned apart from that.
SELECT (EXISTS (SELECT 1 FROM payments p WHERE p.order_id = $1 AND p.status = 'REFUNDED')
    AND NOT EXISTS (SELECT 1 FROM payments p WHERE p.order_id = $1 AND p.status IN ('PAID', 'PARTIALLY_REFUNDED')
         AND NOT EXISTS (SELECT 1 FROM payment_events e WHERE e.payment_id = p.id AND e.payload->>'event' = 'webhook.duplicate_capture')))::boolean AS refunded;

-- name: ListReversedPayments :many
-- Those of ids that the provider took back after they were captured. What happened to
-- another try than the one that was paid does not count: when staff confirm a payment, the
-- provider can name the paid one later. The end of the paid try counts also when its callback
-- came before the one that said paid.
-- A refund that somebody made in the provider's dashboard counts as well. One made here has a
-- row in refunds before the provider hears of it. The provider says 'refund' only when
-- everything is gone, so with a part refunded here the rest was refunded there.
-- only_refunded tells that nothing else than such a refund happened.
SELECT paid.payment_id, bool_and(back.status = 'REFUNDED')::boolean AS only_refunded
FROM payment_events paid
JOIN payment_events back ON back.payment_id = paid.payment_id
  AND (back.status = 'FAILED' OR back.status = 'REFUNDED' AND back.payload->>'transaction_status' = 'refund'
       AND NOT EXISTS (SELECT 1 FROM payments p JOIN refunds r ON r.order_id = p.order_id AND (r.payment_id = p.id OR r.payment_id IS NULL) AND r.status <> 'FAILED'
                       AND (p.status <> 'PARTIALLY_REFUNDED' OR r.settled_at IS NULL) WHERE p.id = paid.payment_id))
  AND (back.created_at > paid.created_at
       OR back.payload->>'transaction_status' IN ('cancel', 'chargeback', 'refund') AND back.payload->>'transaction_id' = paid.payload->>'transaction_id')
WHERE paid.payment_id = ANY(sqlc.arg(ids)::uuid[]) AND paid.status = 'PAID'
  AND NOT EXISTS (SELECT 1 FROM payment_events known WHERE known.payment_id = paid.payment_id AND known.status = 'PAID'
                  AND known.payload->>'transaction_id' <> back.payload->>'transaction_id')
GROUP BY paid.payment_id;

-- name: HasChargeback :one
SELECT EXISTS (SELECT 1 FROM payment_events WHERE payment_id = $1 AND payload->>'transaction_status' = 'chargeback');

-- name: HasRefunds :one
-- One that the provider refused moved no money, and is why staff go to its dashboard.
SELECT EXISTS (SELECT 1 FROM refunds WHERE order_id = sqlc.arg(order_id) AND (payment_id = sqlc.arg(payment_id) OR payment_id IS NULL) AND status <> 'FAILED');

-- name: HasOpenRefund :one
-- A refund that is under way, or whose outcome is not known or not recorded.
SELECT EXISTS (SELECT 1 FROM refunds WHERE order_id = $1 AND settled_at IS NULL AND status <> 'FAILED');

-- name: HasOutsidePartialRefund :one
-- Somebody refunded a part in the provider's dashboard, and nothing was refunded here.
SELECT (EXISTS (SELECT 1 FROM payment_events e WHERE e.payment_id = sqlc.arg(payment_id) AND e.payload->>'transaction_status' = 'partial_refund')
   AND NOT EXISTS (SELECT 1 FROM refunds r JOIN payments p ON p.order_id = r.order_id
                   WHERE p.id = sqlc.arg(payment_id) AND (r.payment_id = p.id OR r.payment_id IS NULL) AND r.status <> 'FAILED'))::boolean;

-- name: ListCapturedPayments :many
SELECT id FROM payments WHERE order_id = $1 AND status IN ('PAID', 'PARTIALLY_REFUNDED');

-- name: GetOpenReturnStatus :one
-- At most one return of an order is open. "" without one.
SELECT COALESCE((SELECT status FROM returns WHERE order_id = $1 AND status IN ('REQUESTED', 'APPROVED', 'RECEIVED') LIMIT 1), '')::text;
