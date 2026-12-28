# Service level objectives

| What | Target | Measured by |
|---|---|---|
| Speed of the shop's routes (`/api/v1`, without `admin` and `analytics`) | 95 % of the requests of each route within 250 ms, over 5 minutes | `toko_http_request_duration_ms` |
| Errors of the API | less than 1 % of the requests answered with a 5xx | `toko_http_requests_total` |
| Outbound webhooks | 99 % of the attempts within 1.5 seconds | `toko_webhook_attempt_duration_ms` |

`POST /checkout` and `POST /payments/intent` include the answer of the payment provider. The load tests
in `perf/k6` use the same 250 ms; [QUERY_TUNING.md](QUERY_TUNING.md) has the last results.

## When a target is missed

The alerts below report it, and each one links to the [runbook](RUNBOOK.md#alerts). A target that is
missed for more than 15 minutes is an incident: write down when it began, how many customers it
affected, the cause, and what prevents it next time.

## Alerts

From `deploy/prometheus/alerts*.yml`. The numbers are fixed in the rules; no variable changes them.

| Alert | Severity | Condition |
|---|---|---|
| `HighErrorRateWarning` / `Critical` | warning / critical | 5xx above 1 % for 5 min / above 3 % and more than 5 in 5 min, for 3 min |
| `HighLatencyP95Warning` / `Critical` | warning / critical | p95 of a shop route above 250 ms for 5 min / above 350 ms for 3 min, with at least 15 requests and more than 5 slow ones in 5 min. Not checkout, payment and shipping quotes, which wait for other services |
| `WebhookP99Slow` | warning | p99 above 1.5 s for 10 min |
| `WebhookDeliveryGivenUp` | warning | a delivery failed in all attempts within the last hour |
| `InFlightSaturationWarning` / `Critical` | warning / critical | more than 320 for 2 min / 380 for 1 min, of 400 requests at once |
| `DBPoolSaturationWarning` / `Critical` | warning / critical | above 75 % for 5 min / above 90 % for 2 min of the connections in use |
| `RedisUnavailable` | critical | the API's Redis breaker is not closed for 2 min |
| `RedisCommandErrors` / `Critical` | warning / critical | any errors for 5 min / more than 0.1 per second for 2 min |
| `LockFailOpen`, `IdempotencyFailOpen` | warning | work without a lock or key within 15 min |
| `PaymentCircuitOpen` | critical | a payment provider's breaker is not closed for 2 min |
| `PaymentRefundNeeded` | warning | a payment must be refunded by hand, within the last hour |
| `PaymentAmountMismatch` | critical | a PAID callback was refused for its amount, within the last hour |
| `HighQueueFailureRate` | warning | more than 5 % of the attempts of a queue fail for 10 min |
| `DLQSizeHighWarn` / `Crit` | warning / critical | more than 50 / 200 dead letters for 10 min |
| `BreakerOpenTooLong` | warning | any breaker is not closed for 15 min |
| `PeriodicJobStalled` | critical | no success for five intervals, for 5 min |
| `PeriodicJobFailing` | warning | more than half of the runs within 2 hours failed |
| `PeriodicJobsMissing` | warning | no process reports the jobs of the worker for 15 min |
| `PeriodicJobItemErrors` | warning | more than 5 items with errors in 30 min |
| `DatabaseGrowsFast` | warning | the database grew by more than 5 GB in a day |
| `ProcessMissing` | critical | the API or the worker is not seen for 5 min |
