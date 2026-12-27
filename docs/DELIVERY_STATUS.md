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
| W0-2 | Baseline gates | doing | build, vet, unit and tenant guard pass at `6d3608e`; lint reports 7 issues |
| W0-3 | Contract check in CI | todo | |
| M1a | Voucher evaluation, errors and release | todo | |
| M1b | Voucher reservation behind a flag, drift report | todo | |
| M2 | One order per checkout attempt | todo | |
| M3 | Loyalty redemption | todo | |
| M4 | Refund cap | todo | |
| M5 | Provider callbacks | todo | |
| M6 | Admin money paths | todo | |
| M7 | Loyalty per tenant: ADR and impact report | todo | |
| M8 | Shipping weight, idempotency key scope | todo | |
| C1 | Product Q&A contract | todo | |
| C2 | Review helpful vote | todo | |
| C3 | Search: saved, suggestions, trending | todo | |
| C4 | Storefront schemas compared with real responses | todo | |
| S1 | Authorization and tenancy tests on every route | todo | |
| S2 | Session, reset, CSRF, CORS, limits, uploads, webhooks | todo | |
| S3 | Two-factor sign-in for staff | todo | |
| S4 | Error responses | todo | |
| S5 | Data protection checklist | todo | |
| S6 | `govulncheck` and secret scanning in CI | todo | |
| S7 | Shutdown, timeouts, retries, Redis loss, job metrics | todo | |
| S8 | Deploy health check and rollback, backup and restore | todo | |
| P1 | Product images | todo | |
| P2 | Search quality | todo | |
| P3 | Admin operations | todo | |
| P4 | Transactional email templates | todo | |
| P5 | Scheduled promotions | todo | |
| P6 | Newsletter confirmation | todo | |
| A1 | Live order status | todo | |
| A2 | Live support chat | todo | |
| A3 | Recommendations | todo | |
| A4 | Feature flags and experiments | todo | |
| A5 | Cart, stock and price notifications | todo | |
| A6 | Loyalty rules, tiers and referrals | todo | |
| A7 | Bundles and quantity pricing | todo | |
| A8 | Tenant branding and settings | todo | |
| Q1 | Performance evidence | todo | |
| Q2 | Test coverage targets | todo | |
| Q3 | Wiring in `internal/app`, dead code, docs | todo | |
| Q4 | Two clean audits in a row | todo | |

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
