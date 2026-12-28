-- How a store gives points (internal/loyalty). The rules are per store, the
-- balance is per user (ADR-012), so the queries on one customer's points name the
-- user and the ones on rules, orders and referrals name the store.
--
-- Lock order: users (KEY SHARE), loyalty_profiles, referrals. Every change of a
-- balance or of loyalty_order_points happens under the lock of the profile.

-- name: GetLoyaltyProgram :one
SELECT enabled, config, updated_at FROM loyalty_programs WHERE tenant_id = sqlc.arg(tenant_id);

-- name: IsDefaultStore :one
SELECT EXISTS (SELECT 1 FROM tenants WHERE id = sqlc.arg(tenant_id) AND slug = 'default');

-- name: ListLoyaltyPrograms :many
SELECT tenant_id, enabled, config, updated_at FROM loyalty_programs ORDER BY tenant_id;

-- name: SaveLoyaltyProgram :one
-- enabledAt is when the program was last switched on. Orders delivered before it
-- earn nothing, so it only moves when a program that was off is switched on.
INSERT INTO loyalty_programs AS p (tenant_id, enabled, config)
VALUES (sqlc.arg(tenant_id), sqlc.arg(enabled), sqlc.arg(config)::jsonb || jsonb_build_object('enabledAt', now()))
ON CONFLICT (tenant_id) DO UPDATE
SET enabled = EXCLUDED.enabled,
    config = CASE WHEN p.enabled THEN EXCLUDED.config || jsonb_build_object('enabledAt', p.config -> 'enabledAt') ELSE EXCLUDED.config END,
    updated_at = now()
RETURNING enabled, config, updated_at;

-- name: ListDeliveredOrdersWithoutPoints :many
-- DELIVERED is the last status of an order, so updated_at is the time it was
-- delivered. Only the deletion of the account touches it later, and that clears
-- user_id.
SELECT o.id, o.user_id
FROM orders o
WHERE o.tenant_id = sqlc.arg(tenant_id)
  AND o.status = 'DELIVERED'
  AND o.user_id IS NOT NULL
  AND o.updated_at >= sqlc.arg(since)::timestamptz
  AND NOT EXISTS (SELECT 1 FROM loyalty_order_points p WHERE p.order_id = o.id)
ORDER BY o.updated_at, o.id
LIMIT sqlc.arg(limit_value);

-- name: LockLoyaltyCustomer :one
-- Taken first, so that the deletion of the account waits for us or we see it done.
SELECT id FROM users WHERE id = sqlc.arg(user_id) FOR KEY SHARE;

-- name: EnsureLoyaltyProfile :exec
INSERT INTO loyalty_profiles (user_id) VALUES (sqlc.arg(user_id)) ON CONFLICT (user_id) DO NOTHING;

-- name: LockLoyaltyProfile :one
SELECT points, lifetime_points FROM loyalty_profiles WHERE user_id = sqlc.arg(user_id) FOR UPDATE;

-- name: GetDeliveredOrderGoods :one
-- goods is what the customer paid for the goods: no shipping, no tax.
SELECT COALESCE(o.order_number, '')::text AS order_number,
       GREATEST(o.pricing_subtotal - o.pricing_discount, 0)::bigint AS goods
FROM orders o
WHERE o.id = sqlc.arg(order_id)
  AND o.tenant_id = sqlc.arg(tenant_id)
  AND o.user_id = sqlc.arg(user_id)
  AND o.status = 'DELIVERED';

-- name: InsertLoyaltyOrderPoints :execrows
-- No row means that the order already got its points.
INSERT INTO loyalty_order_points (order_id, tenant_id, user_id, earned)
VALUES (sqlc.arg(order_id), sqlc.arg(tenant_id), sqlc.arg(user_id), sqlc.arg(earned))
ON CONFLICT (order_id) DO NOTHING;

-- name: MoveLoyaltyPoints :one
-- The only way the program changes a balance: the ledger row is written with it.
WITH moved AS (
  UPDATE loyalty_profiles lp
  SET points = lp.points + sqlc.arg(points)::int
  WHERE lp.user_id = sqlc.arg(user_id)
  RETURNING lp.user_id AS owner, lp.points AS balance
)
INSERT INTO loyalty_transactions (user_id, type, points, balance, description, reference_id, reference_type)
SELECT moved.owner, sqlc.arg(type), sqlc.arg(points)::int, moved.balance, sqlc.arg(description), sqlc.arg(reference_id), sqlc.arg(reference_type)
FROM moved
RETURNING balance;

-- name: SaveLoyaltyStanding :exec
UPDATE loyalty_profiles
SET lifetime_points = sqlc.arg(lifetime_points),
    tier = sqlc.arg(tier),
    tier_progress = sqlc.arg(tier_progress),
    next_tier_threshold = sqlc.narg(next_tier_threshold),
    next_tier_name = sqlc.narg(next_tier_name)
WHERE user_id = sqlc.arg(user_id);

-- Refunds and points. A refund counts once it is settled; the admin refund of a
-- return is the only way money of a delivered order goes back in our books.
-- mark-refunded takes a delivered order only for a second payment of the same
-- order, which never earned points. An order keeps points in proportion to the
-- goods money that stays with the store, rounded down:
--   lost = earned - earned * (goods - refunded) / goods
-- The target covers all refunds of the order at once, so repeating it changes
-- nothing. The next two queries hold the same formula.

-- name: ListCustomersWithRefundedPoints :many
SELECT DISTINCT p.user_id
FROM (
  SELECT f.order_id, sum(f.amount) AS amount
  FROM refunds f
  WHERE f.tenant_id = sqlc.arg(tenant_id) AND f.settled_at IS NOT NULL AND f.status <> 'FAILED'
  GROUP BY f.order_id
) r
JOIN loyalty_order_points p ON p.order_id = r.order_id AND p.tenant_id = sqlc.arg(tenant_id)
JOIN orders o ON o.id = p.order_id
WHERE p.user_id IS NOT NULL
  AND p.reversed < p.earned - div(p.earned::numeric * GREATEST(o.pricing_subtotal - o.pricing_discount - r.amount, 0), NULLIF(o.pricing_subtotal - o.pricing_discount, 0))
ORDER BY p.user_id
LIMIT sqlc.arg(limit_value);

-- name: ListLoyaltyOrdersToSettle :many
-- The orders of a customer, in every store, that owe points: lost is what the
-- refunds cost, reversed what was already taken from the lifetime points, and
-- taken what was already taken from the balance. The balance never goes below
-- zero, so taken can lag behind; the rest is taken from the next points. An order
-- that earned points always has its 'earned' row in the ledger.
WITH ledger AS (
  SELECT t.reference_id AS order_id, COALESCE(-sum(t.points) FILTER (WHERE t.type = 'adjusted'), 0) AS taken
  FROM loyalty_transactions t
  WHERE t.user_id = sqlc.arg(user_id) AND t.reference_type = 'order' AND t.type IN ('earned', 'adjusted')
  GROUP BY t.reference_id
), points AS (
  SELECT p.order_id, p.tenant_id, p.reversed, p.created_at, ledger.taken, COALESCE(o.order_number, '') AS order_number,
         GREATEST(p.reversed, p.earned - div(p.earned::numeric * GREATEST(o.pricing_subtotal - o.pricing_discount - COALESCE(r.amount, 0), 0), NULLIF(o.pricing_subtotal - o.pricing_discount, 0))) AS lost
  FROM ledger
  JOIN loyalty_order_points p ON p.order_id = ledger.order_id AND p.user_id = sqlc.arg(user_id)
  JOIN orders o ON o.id = p.order_id
  LEFT JOIN (
    SELECT f.tenant_id, f.order_id, sum(f.amount) AS amount
    FROM refunds f
    WHERE f.settled_at IS NOT NULL AND f.status <> 'FAILED'
    GROUP BY f.tenant_id, f.order_id
  ) r ON r.order_id = p.order_id AND r.tenant_id = p.tenant_id
)
SELECT points.order_id, points.tenant_id, points.order_number::text AS order_number,
       points.lost::int AS lost, points.reversed, points.taken::int AS taken
FROM points
WHERE points.lost > points.reversed OR points.lost > points.taken
ORDER BY points.created_at, points.order_id;

-- name: SetLoyaltyOrderReversed :exec
UPDATE loyalty_order_points
SET reversed = sqlc.arg(reversed), updated_at = now()
WHERE order_id = sqlc.arg(order_id) AND tenant_id = sqlc.arg(tenant_id) AND user_id = sqlc.arg(user_id);

-- name: GetReferralCode :one
SELECT code FROM referral_codes WHERE tenant_id = sqlc.arg(tenant_id) AND user_id = sqlc.arg(user_id);

-- name: CreateReferralCode :one
-- No row means that the customer got a code meanwhile, or that the code is taken.
INSERT INTO referral_codes (tenant_id, user_id, code)
VALUES (sqlc.arg(tenant_id), sqlc.arg(user_id), sqlc.arg(code))
ON CONFLICT DO NOTHING
RETURNING code;

-- name: CountReferrals :one
-- A pending referral of a deleted account can never be rewarded.
SELECT count(*) FILTER (WHERE status = 'pending' AND referee_id IS NOT NULL) AS pending,
       count(*) FILTER (WHERE status = 'rewarded') AS rewarded
FROM referrals
WHERE tenant_id = sqlc.arg(tenant_id) AND referrer_id = sqlc.arg(referrer_id);

-- name: CreateReferral :execrows
INSERT INTO referrals (tenant_id, referrer_id, referee_id)
SELECT c.tenant_id, c.user_id, sqlc.arg(referee_id)::uuid
FROM referral_codes c
JOIN tenant_memberships m ON m.tenant_id = c.tenant_id AND m.user_id = c.user_id AND m.status = 'ACTIVE'
WHERE c.tenant_id = sqlc.arg(tenant_id)
  AND c.code = sqlc.arg(code)
  AND c.user_id <> sqlc.arg(referee_id)::uuid
ON CONFLICT (tenant_id, referee_id) DO NOTHING;

-- name: ListReferralsToSettle :many
-- Pending referrals with the first order of the new customer that counts: it was
-- delivered hold_days ago, no return is open, and the goods that were not refunded
-- are worth at least min_amount. With an id it looks at that referral only.
SELECT DISTINCT ON (r.id) r.id, r.referrer_id, r.referee_id, o.id AS order_id
FROM referrals r
JOIN orders o ON o.tenant_id = r.tenant_id AND o.user_id = r.referee_id
LEFT JOIN ( -- added up once: a subquery per order reads every refund for every order
  SELECT f.order_id, sum(f.amount) AS amount
  FROM refunds f
  WHERE f.tenant_id = sqlc.arg(tenant_id) AND f.settled_at IS NOT NULL AND f.status <> 'FAILED'
  GROUP BY f.order_id
) refunded ON refunded.order_id = o.id
WHERE r.tenant_id = sqlc.arg(tenant_id)
  AND r.status = 'pending'
  AND (sqlc.narg(id)::uuid IS NULL OR r.id = sqlc.narg(id)::uuid)
  AND o.status = 'DELIVERED'
  AND o.updated_at <= now() - make_interval(days => sqlc.arg(hold_days)::int)
  AND NOT EXISTS (SELECT 1 FROM returns b WHERE b.order_id = o.id AND b.tenant_id = o.tenant_id AND b.status IN ('REQUESTED', 'APPROVED', 'RECEIVED'))
  AND o.pricing_subtotal - o.pricing_discount - COALESCE(refunded.amount, 0) >= sqlc.arg(min_amount)::bigint
ORDER BY r.id, o.updated_at, o.id
LIMIT sqlc.arg(limit_value);

-- name: LockPendingReferral :one
SELECT id FROM referrals
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) AND status = 'pending'
FOR UPDATE;

-- name: SettleReferral :exec
UPDATE referrals
SET status = sqlc.arg(status), reason = sqlc.narg(reason), order_id = sqlc.arg(order_id), settled_at = now()
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) AND status = 'pending';

-- name: GetReferralPerson :one
SELECT email::text AS email, COALESCE(phone, '')::text AS phone FROM users WHERE id = sqlc.arg(user_id);

-- name: ListUsedAddresses :many
-- The saved addresses of a customer and the ones of their orders in this store.
SELECT NULL::uuid AS order_id, COALESCE(a.phone, '')::text AS phone, COALESCE(a.address_line1, '')::text AS line1,
       COALESCE(a.address_line2, '')::text AS line2, COALESCE(a.city, '')::text AS city, COALESCE(a.postal_code, '')::text AS postal_code
FROM addresses a
WHERE a.user_id = sqlc.arg(user_id)
UNION ALL
SELECT o.id, COALESCE(o.shipping_address ->> 'phone', ''), COALESCE(o.shipping_address ->> 'addressLine1', ''),
       COALESCE(o.shipping_address ->> 'addressLine2', ''), COALESCE(o.shipping_address ->> 'city', ''), COALESCE(o.shipping_address ->> 'postalCode', '')
FROM orders o
WHERE o.user_id = sqlc.arg(user_id) AND o.tenant_id = sqlc.arg(tenant_id) AND o.shipping_address IS NOT NULL;

-- name: ListRewardedReferees :many
-- Who already brought this referrer a reward.
SELECT u.email::text AS email, COALESCE(u.phone, '')::text AS phone, COALESCE(o.shipping_address ->> 'phone', '')::text AS order_phone
FROM referrals r
JOIN users u ON u.id = r.referee_id
LEFT JOIN orders o ON o.id = r.order_id AND o.tenant_id = r.tenant_id
WHERE r.tenant_id = sqlc.arg(tenant_id) AND r.referrer_id = sqlc.arg(referrer_id) AND r.status = 'rewarded';
