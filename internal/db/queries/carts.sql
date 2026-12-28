-- name: CreateCart :one
INSERT INTO carts (user_id, anon_id, expires_at, tenant_id)
VALUES ($1, $2, $3, $4)
RETURNING id, user_id, anon_id, applied_voucher_code, created_at, updated_at, expires_at, tenant_id, reminded_at;

-- name: LockCustomerCart :exec
SELECT pg_advisory_xact_lock(hashtextextended('cart:' || sqlc.arg(tenant_id)::uuid::text || ':' || sqlc.arg(user_id)::uuid::text, 0));

-- name: GetCartByID :one
SELECT id, user_id, anon_id, applied_voucher_code, created_at, updated_at, expires_at, tenant_id, reminded_at
FROM carts
WHERE id = sqlc.arg(id)
  AND tenant_id = sqlc.arg(tenant_id)
LIMIT 1;

-- name: GetActiveCartByUser :one
-- now() is the start of the transaction: a cart that another one has ended since would
-- still count as active. As a subquery the time can be looked up in the index.
SELECT id, user_id, anon_id, applied_voucher_code, created_at, updated_at, expires_at, tenant_id, reminded_at
FROM carts
WHERE user_id = sqlc.arg(user_id)
  AND tenant_id = sqlc.arg(tenant_id)
  AND (expires_at IS NULL OR expires_at > (SELECT clock_timestamp()))
ORDER BY updated_at DESC
LIMIT 1;

-- name: GetActiveCartByAnon :one
SELECT id, user_id, anon_id, applied_voucher_code, created_at, updated_at, expires_at, tenant_id, reminded_at
FROM carts
WHERE anon_id = sqlc.arg(anon_id)
  AND tenant_id = sqlc.arg(tenant_id)
  AND (expires_at IS NULL OR expires_at > clock_timestamp())
ORDER BY updated_at DESC
LIMIT 1;

-- name: UpdateCartVoucher :exec
UPDATE carts
SET applied_voucher_code = sqlc.arg(applied_voucher_code),
    updated_at = now()
WHERE id = sqlc.arg(id)
  AND tenant_id = sqlc.arg(tenant_id);

-- name: TouchCart :exec
UPDATE carts
SET updated_at = now(),
    reminded_at = NULL,
    expires_at = sqlc.arg(expires_at)
WHERE id = sqlc.arg(id)
  AND tenant_id = sqlc.arg(tenant_id);

-- name: ExtendCart :exec
-- The shopper looked at the cart. updated_at and reminded_at stay: they tell when it
-- last changed.
-- A cart that a merge has just ended stays ended.
UPDATE carts SET expires_at = sqlc.arg(expires_at)
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id)
  AND (expires_at IS NULL OR expires_at > clock_timestamp());

-- name: EndMergedCart :exec
-- A guest cart whose lines moved to the customer's cart: it ends now, belongs to the
-- customer and no longer holds a voucher.
UPDATE carts
SET user_id = sqlc.arg(user_id), anon_id = NULL, applied_voucher_code = NULL,
    expires_at = clock_timestamp(), updated_at = now()
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id)
  AND (user_id IS NULL OR user_id = sqlc.arg(user_id));

-- name: GetCartByIDForUpdate :one
-- Checkout locks the cart first, so two checkouts of one cart run one after the
-- other. Carts come before orders in the lock order of internal/reservation.
SELECT id, user_id, anon_id, applied_voucher_code, created_at, updated_at, expires_at, tenant_id, reminded_at
FROM carts
WHERE id = sqlc.arg(id)
  AND tenant_id = sqlc.arg(tenant_id)
FOR UPDATE;

-- name: ClearCartVoucher :exec
-- After checkout: the voucher now belongs to the order.
UPDATE carts
SET applied_voucher_code = NULL,
    updated_at = now()
WHERE id = $1;

-- name: DeleteOldGuestCartLines :execrows
-- Empties carts nobody signed in for and nobody can open any more, a batch per run. The
-- cart itself stays: the browser of a guest who comes back still has its id and cannot
-- get another one.
DELETE FROM cart_items WHERE id IN (
  SELECT i.id FROM cart_items i JOIN carts c ON c.id = i.cart_id
  WHERE c.user_id IS NULL AND c.expires_at < sqlc.arg(before)
  LIMIT 5000
);
