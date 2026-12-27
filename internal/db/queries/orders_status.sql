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

-- name: HasReversedPayment :one
-- The provider took back the payment of the goods after it was captured (webhook.go records
-- nothing about earlier tries). A second payment for the same order does not count.
SELECT EXISTS (
  SELECT 1 FROM payments p
  JOIN payment_events paid ON paid.payment_id = p.id AND paid.status = 'PAID'
  JOIN payment_events back ON back.payment_id = p.id AND back.status = 'FAILED' AND back.created_at > paid.created_at
  WHERE p.order_id = $1 AND p.status IN ('PAID', 'PARTIALLY_REFUNDED')
    AND NOT EXISTS (SELECT 1 FROM payment_events e WHERE e.payment_id = p.id AND e.payload->>'event' = 'webhook.duplicate_capture')
)::boolean AS reversed;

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

-- name: IsPaymentReversed :one
SELECT EXISTS (
  SELECT 1 FROM payment_events paid
  JOIN payment_events back ON back.payment_id = paid.payment_id AND back.status = 'FAILED' AND back.created_at > paid.created_at
  WHERE paid.payment_id = $1 AND paid.status = 'PAID'
)::boolean AS reversed;
