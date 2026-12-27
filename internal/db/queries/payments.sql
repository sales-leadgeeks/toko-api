-- name: CreatePayment :one
INSERT INTO payments (
    order_id,
    provider,
    channel,
    status,
    provider_payload,
    intent_token,
    redirect_url,
    amount,
    created_at,
    updated_at,
    expires_at,
    tenant_id,
    provider_reference
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now(), now(), $9, $10, $11)
RETURNING id, order_id, provider, status, provider_payload, created_at, updated_at, channel, intent_token, redirect_url, amount,
          expires_at, tenant_id, refunded_amount, provider_reference;

-- name: UpdatePaymentStatus :exec
UPDATE payments
SET status = $2,
    provider_payload = $3,
    updated_at = now()
WHERE id = $1;

-- name: GetLatestPaymentByOrder :one
SELECT id, order_id, provider, status, provider_payload, created_at, updated_at, channel, intent_token, redirect_url, amount,
       expires_at, tenant_id, refunded_amount, provider_reference
FROM payments
WHERE order_id = $1
ORDER BY created_at DESC
LIMIT 1;

-- name: HoldPaymentForReview :exec
-- The provider has the money and decides whether to take it. The order must not expire
-- before that.
UPDATE payments SET expires_at = GREATEST(expires_at, sqlc.arg(until)), updated_at = now()
WHERE id = sqlc.arg(id) AND status = 'PENDING';

-- name: InsertPaymentEvent :exec
INSERT INTO payment_events (payment_id, status, payload)
VALUES ($1, $2, $3);

-- Expires every still-pending intent of an order (superseded intents
-- included). Callers hold the order row lock.
-- name: ExpirePendingPaymentsByOrder :many
UPDATE payments
SET status = 'EXPIRED',
    updated_at = now()
WHERE order_id = $1
  AND status = 'PENDING'
RETURNING id;

-- Every payment of an order, newest first, locked. Callers hold the order row
-- lock (lock order: internal/reservation) and pick the payment they act on.
-- NO KEY UPDATE serialises with the refund flows, which lock the payment row,
-- without blocking the FK checks of payment_events inserts.
-- name: ListPaymentsByOrderForUpdate :many
SELECT id, order_id, provider, status, provider_payload, created_at, updated_at, channel, intent_token, redirect_url, amount,
       expires_at, tenant_id, refunded_amount, provider_reference
FROM payments
WHERE order_id = $1
ORDER BY created_at DESC, id DESC
FOR NO KEY UPDATE;

-- The payment that describes the order to people: a captured payment (PAID or
-- PARTIALLY_REFUNDED) if there is one, then a REFUNDED one, else the latest.
-- An order can be settled by an older intent than its latest one. The status
-- subqueries of the admin order, export and invoice queries use the same rule.
-- name: GetCurrentPaymentByOrder :one
SELECT id, order_id, provider, status, provider_payload, created_at, updated_at, channel, intent_token, redirect_url, amount,
       expires_at, tenant_id, refunded_amount, provider_reference
FROM payments
WHERE order_id = $1
ORDER BY CASE status WHEN 'PAID' THEN 0 WHEN 'PARTIALLY_REFUNDED' THEN 0 WHEN 'REFUNDED' THEN 1 ELSE 2 END,
         created_at DESC, id DESC
LIMIT 1;
