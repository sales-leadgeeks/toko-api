-- name: LockOrderForProof :one
-- The order a customer uploads a transfer proof for.
SELECT status FROM orders
WHERE id = sqlc.arg(order_id) AND tenant_id = sqlc.arg(tenant_id) AND user_id = sqlc.arg(user_id)
FOR UPDATE;

-- name: CountPaymentProofs :one
-- Run it after LockOrderForProof, as a statement of its own: only then does it
-- see the proofs of the request the lock waited for.
SELECT count(*) FROM payment_proofs WHERE order_id = $1;

-- name: CountRecentProofs :one
SELECT count(*) FROM payment_proofs WHERE user_id = $1 AND created_at > now() - interval '1 day';

-- name: GetOrderNumber :one
-- The caller holds the lock of LockOrderForProof.
SELECT order_number FROM orders WHERE id = $1;

-- name: SummarizePaymentProofs :one
SELECT count(*)::int AS count, min(created_at)::timestamptz AS first_at FROM payment_proofs WHERE order_id = $1;

-- name: CreatePaymentProof :one
INSERT INTO payment_proofs (order_id, user_id, filename, content_type, content)
VALUES ($1, $2, $3, $4, $5)
RETURNING id;

-- name: ListPaymentProofs :many
-- An order without proofs gives one row with a null proof; no row means that
-- the store has no such order.
SELECT p.id, p.filename, p.content_type, p.created_at, COALESCE(length(p.content), 0)::int AS size
FROM orders o
LEFT JOIN payment_proofs p ON p.order_id = o.id
WHERE o.id = sqlc.arg(order_id) AND o.tenant_id = sqlc.arg(tenant_id)
ORDER BY p.created_at;

-- name: GetPaymentProof :one
SELECT p.filename, p.content
FROM payment_proofs p
JOIN orders o ON o.id = p.order_id
WHERE p.id = sqlc.arg(proof_id) AND o.id = sqlc.arg(order_id) AND o.tenant_id = sqlc.arg(tenant_id);
