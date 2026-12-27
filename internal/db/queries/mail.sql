-- What a mail shows. The queries about an order name the store of the event.

-- name: GetStoreForMail :one
-- The name and address staff saved in the settings, or those of the tenant.
SELECT COALESCE(NULLIF(btrim((
         SELECT s.value #>> '{}' FROM tenant_settings s
         WHERE s.tenant_id = t.id AND s.key = 'storeName' AND jsonb_typeof(s.value) = 'string')), ''), t.name)::text AS name,
       COALESCE(NULLIF(btrim((
         SELECT s.value #>> '{}' FROM tenant_settings s
         WHERE s.tenant_id = t.id AND s.key = 'contactEmail' AND jsonb_typeof(s.value) = 'string')), ''), t.contact_email, '')::text AS contact
FROM tenants t
WHERE t.id = sqlc.arg(tenant_id);

-- name: GetOrderForMail :one
-- No row when the order has no customer (any more).
SELECT o.id, o.order_number, o.pricing_subtotal, o.pricing_discount, o.pricing_tax, o.pricing_shipping, o.pricing_total,
       o.shipping_address, o.created_at,
       u.name AS customer_name, u.locale AS customer_locale,
       COALESCE(p.order_updates, true) AS order_updates,
       (SELECT max(pm.expires_at) FROM payments pm
        WHERE pm.order_id = o.id AND pm.tenant_id = o.tenant_id AND pm.status = 'PENDING')::timestamptz AS pay_before
FROM orders o
JOIN users u ON u.id = o.user_id
LEFT JOIN user_privacy_preferences p ON p.user_id = u.id
WHERE o.id = sqlc.arg(id) AND o.tenant_id = sqlc.arg(tenant_id);

-- name: GetShipmentForMail :one
SELECT COALESCE(courier, '')::text AS courier, COALESCE(tracking_number, '')::text AS tracking_number
FROM shipments
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id);

-- name: GetReturnForMail :one
SELECT r.reason, COALESCE(f.amount, 0)::bigint AS refund_amount
FROM returns r
LEFT JOIN refunds f ON f.return_id = r.id AND f.tenant_id = r.tenant_id
WHERE r.id = sqlc.arg(id) AND r.tenant_id = sqlc.arg(tenant_id);

-- name: GetMailRecipient :one
SELECT name, locale FROM users WHERE id = $1;
