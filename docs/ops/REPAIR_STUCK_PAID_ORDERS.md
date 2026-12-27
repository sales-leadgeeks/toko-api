# Repair: orders stuck in PAID with a shipment

An order moves to `PACKED` when its shipment is created, and on to `SHIPPED`, `OUT_FOR_DELIVERY` and
`DELIVERED` with the courier's updates. Older releases could not do this, so an order may still be
`PAID` although it has a shipment. The API creates no such orders now; expect to find none. The repair
is for shipments that came in another way, for example by SQL.

Run it by hand, for one store at a time (`SELECT id, slug FROM tenants;`).

## 1. Look

```sql
SELECT o.id, o.order_number, s.id AS shipment_id, COALESCE(s.last_status, s.status) AS shipment_status, s.last_event_at
FROM orders o JOIN shipments s ON s.order_id = o.id AND s.tenant_id = o.tenant_id
WHERE o.tenant_id = '<tenant>' AND o.status = 'PAID';
```

No rows: there is nothing to repair. Otherwise check every row.

## 2. Repair

```sql
BEGIN;
UPDATE orders o
SET status = CASE COALESCE(s.last_status, s.status)
               WHEN 'SHIPPED' THEN 'SHIPPED'::order_status
               WHEN 'OUT_FOR_DELIVERY' THEN 'OUT_FOR_DELIVERY'::order_status
               WHEN 'DELIVERED' THEN 'DELIVERED'::order_status
               ELSE 'PACKED'::order_status
             END,
    updated_at = now()
FROM shipments s
WHERE s.order_id = o.id AND s.tenant_id = o.tenant_id AND o.tenant_id = '<tenant>' AND o.status = 'PAID'
RETURNING o.id, o.status;
```

Compare the rows with step 1, then `COMMIT;` or `ROLLBACK;`. A second run changes nothing.

Customers get no message about the change. Orders that become `DELIVERED` earn loyalty points when the
store has a loyalty program.
