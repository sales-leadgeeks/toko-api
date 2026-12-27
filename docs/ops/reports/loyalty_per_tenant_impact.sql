-- Impact of keeping loyalty balances per tenant (read only). See ADR-012.
--
--   psql "$DATABASE_URL" -f docs/ops/reports/loyalty_per_tenant_impact.sql
--
-- "Home" tenants are those where the customer has an active membership.
BEGIN TRANSACTION READ ONLY;

\echo '1. Profiles and points by number of tenants the customer belongs to'
WITH homes AS (
  SELECT lp.user_id, lp.points, lp.lifetime_points,
         (SELECT count(*) FROM tenant_memberships tm WHERE tm.user_id = lp.user_id AND tm.status = 'ACTIVE') AS tenants
  FROM loyalty_profiles lp
)
SELECT LEAST(tenants, 5) AS tenants_up_to_5,
       count(*)          AS profiles,
       sum(points)       AS points,
       sum(lifetime_points) AS lifetime_points
FROM homes
GROUP BY 1
ORDER BY 1;

\echo '2. Customers whose balance needs a decision: more than one tenant with paid orders'
WITH paid AS (
  SELECT lp.user_id, lp.points, o.tenant_id, sum(o.pricing_total) AS spent
  FROM loyalty_profiles lp
  JOIN orders o ON o.user_id = lp.user_id AND o.status IN ('PAID', 'PACKED', 'SHIPPED', 'OUT_FOR_DELIVERY', 'DELIVERED')
  WHERE lp.points > 0
  GROUP BY lp.user_id, lp.points, o.tenant_id
)
SELECT count(*) AS customers, COALESCE(sum(points), 0) AS points
FROM (SELECT user_id, points FROM paid GROUP BY user_id, points HAVING count(*) > 1) multi;

\echo '3. Ledger rows that name their order, and so their tenant'
SELECT lt.type,
       count(*)                                  AS rows,
       count(o.id)                               AS with_order,
       count(*) - count(o.id)                    AS without_order,
       sum(lt.points)                            AS points
FROM loyalty_transactions lt
LEFT JOIN orders o ON lt.reference_type = 'order' AND o.id = lt.reference_id
GROUP BY lt.type
ORDER BY lt.type;

\echo '4. Profiles whose balance differs from the sum of their ledger'
SELECT count(*) AS profiles, COALESCE(sum(abs(diff)), 0) AS points
FROM (
  SELECT lp.points - COALESCE((SELECT sum(lt.points) FROM loyalty_transactions lt WHERE lt.user_id = lp.user_id), 0) AS diff
  FROM loyalty_profiles lp
) d
WHERE diff <> 0;

\echo '5. Rewards (shared by all tenants today)'
SELECT count(*) AS rewards, count(*) FILTER (WHERE active) AS active FROM loyalty_rewards;

COMMIT;
