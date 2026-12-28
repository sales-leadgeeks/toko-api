Run state: in-progress

# Delivery status

Working memory for the delivery of `toko-api`. Read this first when resuming.
Item titles are neutral on purpose: this repository is public.

States: `todo`, `doing`, `done`, `blocked-operator`.
`done` means finished, tested and pushed to the delivery branch. Release to
production is tracked separately in the "Release" section.

## Release

| What | Value |
|---|---|
| Delivery branch | `claude/relaxed-sagan-21181s` on `sales-leadgeeks/toko-api` |
| Base | `6d3608e`, equal to `main` of `noah-isme/toko-api` at the start |
| Deployed to production | Nothing from this branch yet |

The session that does this work can push only to the fork above. It has no write
access to `noah-isme/toko-api`, so nothing here has run through "Deploy
Production". Handoff entries therefore stay `planned`, marked **Built** when the
code is finished. See OP-01 in [OPERATOR_TODO.md](OPERATOR_TODO.md).

## Work items

| ID | Title | State | Evidence |
|---|---|---|---|
| W0-1 | Contract plan for the storefront | done | `docs/WEB_HANDOFF.md` |
| W0-2 | Baseline gates | done | `1eb1c9d`; lint job in CI; build, vet, lint, unit, tenant guard and integration pass |
| W0-3 | Contract check in CI | done | `internal/app/contract_*_test.go`, `internal/testutil/openapitest`; no known mismatch left |
| M1a | Voucher evaluation, errors and release | done | migrations 000071-000072; `internal/voucher/evaluate_test.go`, `internal/checkout/voucher_test.go`, `internal/reservation/voucher_integration_test.go`, `TestCheckoutExpiryIntegration_ReservedVoucherReleased` |
| M1b | Voucher reservation behind a flag, drift report | done | `VOUCHER_RESERVE_AT_CHECKOUT` (off); `TestConcurrentReservationsStayWithinTheLimit`; drift report; OP-04, OP-05 |
| M2 | One order per checkout attempt | done | migrations 000073-000074; `internal/checkout/attempt_test.go`; OP-06 |
| M3 | Loyalty redemption | done | migrations 000075-000076; `internal/loyalty/redeem_test.go`; OP-07 |
| M4 | Refund cap | done | migrations 000079-000080; `TestAdminRefundReservesInFlightRefundOfAnotherReturn`, `TestAdminRefundOfTwoReturnsRacesOnPaymentRow` |
| M5 | Provider callbacks | done | `internal/payment/callback_*_test.go`; alert `PaymentAmountMismatch`; OP-03 |
| M6 | Admin money paths | done | `internal/order/admin_cancel_paid_integration_test.go`, `internal/payment/admin_confirm_integration_test.go` |
| M7 | Loyalty per tenant: ADR and impact report | blocked-operator | ADR-012, `docs/ops/reports/loyalty_per_tenant_impact.sql`; OP-08 |
| M8 | Shipping weight, idempotency key scope | done | migration 000077; `internal/checkout/weight_test.go`, `TestParcelWeight`, `TestIdemKeyScope` |
| C1 | Product Q&A contract | done | `internal/qa/qa_test.go` |
| C2 | Review helpful vote | done | migration 000078; `internal/reviews/reviews_test.go` |
| C3 | Search: saved, suggestions, trending | done | migration 000081; `internal/search/search_test.go`; worker job `search_alerts` |
| C4 | Storefront schemas compared with real responses | done | contract check without known mismatch; storefront real-API E2E 13 of 13 at `f336d39` |
| S1 | Authorization and tenancy tests on every route | done | `internal/app/access_matrix_test.go` with one entry per route in `access_routes_test.go`, `TestCartOwnership`; `tenant_guard` checks customer queries too |
| S2 | Session, reset, CSRF, CORS, limits, uploads, webhooks | done | `internal/auth/auth_integration_test.go`, `internal/security/*_test.go`, `internal/payment/proof_test.go`, `TestUploadProofIntegration`, `TestHttpClientTargets`; OP-10, OP-11, OP-12 |
| S3 | Two-factor sign-in for staff | done | `STAFF_2FA_ENABLED` (off); migration 000082; `TestTwoFactorIntegration`, RFC 6238 vectors, contract scenario; OP-09 |
| S4 | Error responses | done | `TestErrorAnswers`, `TestErrorAnswersHoldNoErrorText` |
| S5 | Data protection checklist | done | `docs/ops/DATA_PROTECTION.md`; migrations 000083-000084; `internal/privacy/privacy_test.go`, `TestExportCoversEveryTable`; OP-13 |
| S6 | `govulncheck` and secret scanning in CI | done | `.github/workflows/security.yml`; Go 1.26.12 and current modules: no reachable finding; actions pinned by commit |
| S7 | Shutdown, timeouts, retries, Redis loss, job metrics | done | `TestAPIProcessShutsDownInOrder`, `TestWorkerProcessFinishesTheTaskUnderWay`, `TestRedisOutage`, `internal/httpserver`, `internal/redisclient`, `deploy/prometheus/alerts_test.yml`; OP-18, OP-19, OP-20 |
| S8 | Deploy health check and rollback, backup and restore | done | `deploy/release.sh`, `scripts/ops/{backup,restore}.sh` with tests, `docs/ops/DISASTER_RECOVERY.md`; OP-15, OP-16, OP-17. Not run on GitHub or a real host yet |
| P1 | Product images, review photos | done | `MEDIA_STORAGE_ENABLED` (off); migration 000085; `internal/media`, `internal/admin/images_integration_test.go`, `TestReviewPhotos`; adapter also run against a real S3 gateway; OP-14 |
| P2 | Search quality | done | migration 000086; `internal/catalog/search_terms_integration_test.go`, `internal/catalog/correction.go` |
| P3 | Admin operations | done | migration 000088; `internal/stockalert`, `TestBulkStatusIntegration`, `TestListExportsIntegration`, `TestReportPDF`, `TestReturnListsShowTheRefundAndPages`, `TestAdminReviews`, `TestProductIsSavedAsAWholeIntegration`; import and bulk catalog actions existed |
| P4 | Transactional email templates | done | `internal/mail` (golden files), `internal/notify/email_content_integration_test.go`, `internal/platform/return_events_integration_test.go`; WEB-37 |
| P5 | Scheduled promotions, current cart prices | done | `TestIntegrationSalesFollowTheirSchedule`, `internal/checkout/price_test.go` |
| P6 | Newsletter confirmation | done | `NEWSLETTER_DOUBLE_OPT_IN` (off); `internal/newsletter/newsletter_test.go`; WEB-36, OP-21 |
| A1 | Live order status | done | `ORDER_EVENTS_ENABLED` (off); `internal/stream`, `TestOrderEvents`; WEB-40, OP-22 |
| A2 | Live support chat | done | `SUPPORT_CHAT_ENABLED` (off); `internal/support`, `TestEventsMissNothing`; WEB-41, OP-22 |
| A3 | Recommendations | done | `RECOMMENDATIONS_V2_ENABLED` (off); `internal/recommendations`, worker job `recommendation_pairs`; WEB-42, OP-26 |
| A4 | Feature flags and experiments | done | `EXPERIMENTS_ENABLED` (off); `internal/experiments` (fixed vectors for the assignment); WEB-43, OP-27 |
| A5 | Cart, stock and price notifications | done | `CART_REMINDERS_ENABLED` (off); `internal/marketing/reminders_test.go`; WEB-44, OP-23 |
| A6 | Loyalty rules, tiers and referrals | done | `LOYALTY_PROGRAM_ENABLED`, `REFERRALS_ENABLED` (off), `LOYALTY_PROGRAM_STORES`; `internal/loyalty` (ledger and referral limit tested under concurrency), worker job `loyalty`; WEB-45, OP-25 |
| A7 | Bundles and quantity pricing | done | `BUNDLES_ENABLED`, `QUANTITY_PRICING_ENABLED` (off); `internal/cart/pricer.go`, `internal/pricing/bundles_test.go`, `internal/checkout/bundles_test.go`; WEB-46, OP-24 |
| A8 | Tenant branding and settings | done | `internal/storefront`, `internal/features`; WEB-47 |
| Q1 | Performance evidence | done | `docs/ops/QUERY_TUNING.md`, `perf/seed_large.sql`, `perf/k6/store_mix.js`, `perf/k6/mixed_checkout.js`; migrations 96-99; WEB-27 |
| Q2 | Test coverage targets | done | Statements covered by the tests of all packages: checkout 86 %, payment 85 %, order 86 %, voucher 84 %, refunds and returns (`internal/platform`) 87 %, auth 82 %. `TestDatabaseFaults` fails every query of every route once; what it found is fixed: a change happens completely or not at all, and domain events are stored in the transaction of their change. |
| Q3 | Wiring in `internal/app`, dead code, docs | done | `cmd/api/main.go` only starts and stops the server; `internal/app` puts the services, limits and routes together and has the tests of the whole API. Unused packages, queries, settings and three dependencies are gone. Every document was compared with the code |
| Q4 | Two clean audits in a row | doing | Rounds 1 to 15 (security, money, tenancy, contract, performance, documentation) are worked in; two clean rounds are still to come; migrations 100-110; WEB-48, WEB-49; `internal/app/abuse_test.go`, `internal/app/money_test.go`, `internal/app/malformed_test.go` |

## Decision log

- 2026-12-27: Work goes to the delivery branch and a pull request, because the
  session cannot push to the production repository.
- 2026-12-27: `POST /checkout/draft` reports a voucher problem inside a `201`
  answer, while `POST /checkout` refuses the order. The review page keeps working
  and can still explain the missing discount.
- 2026-12-27: Event streams use `fetch` with the bearer token, not
  `EventSource`, which cannot send that header.
- 2026-12-27: `GET /search` is not built. `GET /products?include=facets` already
  serves the same need.
- 2026-12-27: Per-customer voucher limit: not set means the configured default, `0`
  means unlimited. The cart, draft, checkout and admin preview share one rule.
- 2026-12-27: A released voucher use keeps its row with status `RELEASED`, so the
  history stays complete.
- 2026-12-27: Order numbers come from a per-day counter outside the checkout
  transaction. They stay unique but may have gaps.
- 2026-12-27: `POST /carts/{id}/apply-voucher` keeps its `400` status and now uses the
  codes its contract lists (`VOUCHER_INVALID`, `VOUCHER_MIN_SPEND`,
  `VOUCHER_ALREADY_USED`), which the storefront already translates.
- 2026-12-27: A cart where no line has a weight stays one parcel of the default weight,
  so shipping prices change only for stores that enter weights.
- 2026-12-27: The contract check validates real answers with JSON Schema, because
  `openapi.yaml` is OpenAPI 3.1. Every new endpoint needs a scenario in
  `cmd/api/contract_scenarios_*_test.go`.
- 2026-12-27: Where the storefront and a handler disagreed, the answer keeps its old
  fields and gains the ones the storefront reads.
- 2026-12-27: Cancelling a paid order keeps its voucher use: the order was paid with it.
- 2026-12-27: `XENDIT_CALLBACK_TOKEN` is checked at start by the API only. The worker
  receives no callbacks and keeps ending unpaid orders without it.
- 2026-12-27: An order shows its captured payment first, else the latest one, because
  an older invoice can settle it.
- 2026-12-27: Searches are recorded by an explicit `POST /search/events` from the
  browser. The storefront renders product lists on its server, so recording
  `GET /products` would see one visitor for all of them.
- 2026-12-27: A used refresh token answers for 30 seconds with the same next token,
  because two tabs, or a page that is left while it refreshes, send it twice. The next
  token is derived from the old one, so nothing extra is stored.
- 2026-12-27: Two-factor sign-in answers `401 TWO_FACTOR_REQUIRED` on login. Accounts
  that do not use it see no change, so the storefront can follow later.
- 2026-12-27: `X-Forwarded-For` is read only from listed proxies, by default the same
  machine.
- 2026-12-27: Deleting an account keeps orders, payments, transfer proofs, returns and
  refunds without the person, and waits until open orders and returns are finished.
- 2026-12-27: Marketing mail and analytics are off until a customer agrees. Customers
  who saved a choice before keep it.
- 2026-12-27: Images are uploaded through the API, not with signed upload links. The
  API can then check them, turn them upright, remove the place a photo was taken and
  make the sizes, and the storefront needs one request.
- 2026-12-27: Files of deleted images are listed by a database trigger and deleted by
  the worker, so deleting a product or an account leaves nothing behind.
- 2026-12-27: The search stays in Postgres behind the `catalog.QueryProvider`
  interface. Brand and category names are part of the stored search text; the worker
  writes it for older products, so the migration does not rewrite the table.
- 2026-12-27: A new route needs an entry in the access matrix, which sends it as every
  role, as another store and as another customer. The test fails without one.
- 2026-12-27: The data export covers the account in all stores, since the account is one
  person. Every other customer query names the store.
- 2026-12-27: Low stock is found by a worker job and not where stock changes. Checkout
  stays fast and every way to change stock is covered.
- 2026-12-27: Only unpaid orders are cancelled in bulk, since a paid one may need a refund.
- 2026-12-27: Flash sales and vouchers follow their times in every query. No job has to
  switch them, so a stopped worker cannot leave a sale on.
- 2026-12-27: Cart lines have the current price instead of the price at the time they
  were added. The checkout never charges more than the shopper last saw: a price that
  rose since is refused once with `PRICE_CHANGED`.
- 2026-12-27: Go 1.26. The last 1.24 release has known vulnerabilities that this code
  reaches, and its line gets no more fixes.
- 2026-12-27: `/health/ready` stays `200` while Redis is away. The API works without
  it, and an outage must not take every instance out of rotation.
- 2026-12-27: The deploy puts the previous binaries back when the new ones are not
  healthy. Migrations stay, since they only add.
- 2026-12-27: The `orderUpdates` choice stops only mail about the parcel (shipped, out
  for delivery, delivered). Mail about the order, its payment and refunds is part of the
  sale and is always sent.
- 2026-12-27: Newsletter mail links to the storefront's pages only while
  `NEWSLETTER_DOUBLE_OPT_IN` is on, so that no mail links to a page that is not live.
- 2026-12-27: Event streams read the database every second or two with one query for all
  open streams of a process. Every change is noticed whoever makes it, and nothing depends
  on Redis.
- 2026-12-27: Cart reminders need the customer's own choice (`cartReminders`), separate
  from `marketingEmails`. The weekly limit of three messages also holds for alert mail,
  but only while the reminders are switched on, so that nothing changes before.
- 2026-12-27: A bundle is a discount on ordinary cart lines, not a line of its own. Stock,
  shipping weight, returns and reports work as before.
- 2026-12-27: Bundle savings come off before a voucher. Otherwise a percentage voucher
  would give a discount on money nobody pays.
- 2026-12-27: Loyalty points are given and taken back by a job that compares orders and
  refunds with what was booked, not by the code that changes an order. It sees every path
  and catches up after a pause.
- 2026-12-27: Only the stores in `LOYALTY_PROGRAM_STORES` (default: the default store) can
  run a loyalty program while the balance is shared by all stores (ADR-012, OP-08).
- 2026-12-27: Customers count in experiments only with `analyticsTracking`. That makes the
  numbers smaller, but nobody is measured who did not agree. Everybody gets a variant.
- 2026-12-27: The public API never tells a client the text of an unexpected error. A test
  fails when an answer is built from `err.Error()`.
- 2026-12-27: `GET /carts` answers for the signed-in customer only with `owner=me`. With a
  token alone, a browser that still has a guest cart would lose sight of it.
- 2026-12-27: Checkout takes an optional `expectedTotal`. Prices of lines and bundles are
  compared anyway; this also covers a voucher or a tax that changed.
- 2026-12-27: Staff who confirm a payment choose between a transfer and the gateway. A
  transfer is a payment of its own, so that a refund is never sent to a gateway that has
  no money of this order.
- 2026-12-27: A shipment only moves forward, but may leave out steps, since couriers do.
- 2026-12-27: Redeeming a loyalty reward takes the points and records it. Staff hand out
  the reward; no voucher is created, as before.
- 2026-12-27: A bundle that staff delete stays in the database while carts refer to it, so
  that the checkout can say that it no longer saves anything.
- 2026-12-27: An unknown subdomain selects the default store, as before, and a store whose
  slug is the subdomain is selected by it. `X-Tenant-ID` still wins.
- 2026-12-27: Order numbers of a day start at 10000. The release before counts the orders
  of the day, so it can go on below that after a rollback.
- 2026-12-27: Ratings are kept in a table by a trigger instead of being cached. The trigger
  sees every way to write a review, also those of the release before.
- 2026-12-27: Failed tasks are kept for 90 days and carts of guests for 90 days after they
  expired. Both can hold personal data, and nobody repeats a mail that old. The emptied cart
  stays, because a browser that knows its id cannot replace it.
- 2026-12-27: The limit for all callers together counts guests only. Customers and staff have
  their own limits and must not be locked out by a crowd.
- 2026-12-27: The product form of the storefront sends every variant with the stock and price
  it was opened with. A stock that could be the one before the latest sales is refused with an
  explanation, and a price that equals the old one of the product follows it. `stockBaseline` makes the
  first exact.
- 2026-12-27: A product with several variants is no longer added to a cart without naming one
  (`VARIANT_REQUIRED`). Before, the line could be added but never ordered.
- 2026-12-27: The first Midtrans link of an order keeps the id of the order, so that the
  release before can settle it after a rollback. Further links get their own.
- 2026-12-27: A refund that a gateway accepted is recorded at once, and a worker job follows it.
  Waiting for the gateway would keep the return open for days in the normal case.
- 2026-12-27: Order mail also goes to addresses that are not confirmed, since it is about a
  purchase. In mail of stores that are not the operator's, links in titles and names are left out.
- 2026-12-27: `GET /vouchers` lists every usable code, as documented and as the storefront's
  voucher page expects. Codes for single customers would need a field that hides them.
- 2026-12-27: A customer can have five unpaid orders (`CHECKOUT_MAX_UNPAID_ORDERS`), because each
  holds stock. Staff are told about the first transfer proof of an order, which holds it for
  three days.
- 2026-12-27: Whoever becomes staff chooses a new password by mail. An address can have been
  registered by somebody else. Without a mail server nothing changes.
- 2026-12-27: Only platform administrators open stores (`STORE_SIGNUP_ENABLED=false`). The storefront
  does not offer it, and an owner can start work that all stores feel. Large catalog changes also wait
  for each other, so that they never take more than two database connections.
- 2026-12-27: A request gives its slot back before its answer is sent. A client that does not read
  keeps only its own connection. Uploads and answers of more than 256 KB share slots of their own, of
  which one address gets eight.
- 2026-12-27: Mail to new addresses has one limit for all (500 an hour), so that a flood of
  registrations does not use up the mail account for orders. The registration works without the mail.
- 2026-12-27: A chargeback after the parcel was sent is announced to staff but not booked. A refund
  belongs to a return here, and nobody sends goods back in that case.
- 2026-12-27: Requests that are expensive have limits of their own: 100 lines in a cart, 20 orders of a
  customer in a day, five data exports in an hour and one at a time. One account could otherwise keep all
  database connections busy.
- 2026-12-28: Of one address, four requests run at once and the others wait (`HTTP_MAX_PER_ADDRESS`), one
  less than the API has database connections. A limit
  per minute does not help when the whole minute is sent at the same moment. Refusing instead of waiting
  would break pages that load many things at once.
- 2026-12-28: Mail about orders and alerts to addresses that nobody confirmed has one limit for all (1000 an
  hour), and a customer gets ten alert mails a week. Somebody with many accounts could otherwise use the shop
  to send mail to strangers, until its mail provider blocks it.
- 2026-12-28: Views of products and exposures of experiments can be invented, since a guest is known by an id
  that the client chooses. Both features are off by default and decide suggestions only.
- 2026-12-28: An order whose payment the provider took back cannot be packed or shipped. Until then only a
  notification said so, which staff without the permission for refunds do not get. A payment that comes
  back after a dispute needs a new order, which is rare before the parcel is sent.
- 2026-12-27: Points taken for a refund that failed later are not given back by themselves. It needs a
  gateway that gives an accepted refund up and a return that is then closed without one.
- 2026-12-27: A product form with a new price for the product and for one variant, and the old price
  for another variant, is refused with an explanation. Both ways to read it would charge somebody a
  price that nobody chose.
- 2026-12-27: Until the storefront has a dialog to confirm a transfer, staff use the request in the
  runbook (OP-31).
