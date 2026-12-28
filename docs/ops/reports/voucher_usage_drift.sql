-- Voucher usage report (read only).
--
-- vouchers.used_count should equal the number of RESERVED and USED rows in
-- voucher_usages. This lists every voucher where it does not.
--
--   psql "$DATABASE_URL" -f docs/ops/reports/voucher_usage_drift.sql
--
-- No rows means there is nothing to correct. See OP-04 in docs/OPERATOR_TODO.md.
BEGIN TRANSACTION READ ONLY;
SELECT v.tenant_id,
       v.code,
       v.usage_limit,
       v.used_count                              AS recorded,
       count(vu.id)                              AS actual,
       v.used_count - count(vu.id)               AS drift
FROM vouchers v
LEFT JOIN voucher_usages vu ON vu.voucher_id = v.id AND vu.status IN ('RESERVED', 'USED')
GROUP BY v.id
HAVING v.used_count <> count(vu.id)
ORDER BY abs(v.used_count - count(vu.id)) DESC, v.tenant_id, v.code;
COMMIT;
