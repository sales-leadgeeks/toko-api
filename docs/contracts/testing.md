# Testing & Development Info

> **Last Updated:** 2026-12-27

`go run ./cmd/tools/seeder` fills a development database with a store, products, vouchers and accounts.
Its accounts and their password are in [`cmd/tools/seeder/main.go`](../../cmd/tools/seeder/main.go). Never run it on
a production database.

## Payments

`PAYMENT_PROVIDER=stub` creates payment links without a provider and needs no key. With Midtrans and
`PAYMENT_SANDBOX=true`, this card works:

```
Card Number: 4811 1111 1111 1114
CVV: 123
Expiry: any month in the future
```

## Vouchers of the seeder

| Code | Discount | Minimum spend |
|---|---|---|
| `DISC10` | 10%, no maximum | 50,000 |
| `DISC20` | 20%, no maximum | 100,000 |
| `FREE50K` | 50,000 | 200,000 |

## Requests without a token

A `curl` call without a bearer token needs a [CSRF token](README.md#csrf-token). `verify_all.sh` shows how to send it.
