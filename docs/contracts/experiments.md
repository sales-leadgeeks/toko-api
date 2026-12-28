# Feature Flags and Experiments

> **Last Updated:** 2026-12-27

Flags switch a part of the storefront on for a share of the visitors. Experiments show each
visitor one of several variants and count who saw which. Both belong to one store
(`X-Tenant-ID`). Every endpoint answers `404 FEATURE_DISABLED` while `EXPERIMENTS_ENABLED` is off.

## What a visitor gets

`GET /api/v1/features?anonId=...`

```json
{
  "data": {
    "flags": { "new-product-card": true },
    "experiments": { "checkout-cta": { "variant": "b" } }
  }
}
```

A signed-in customer is known by the account and `anonId` is ignored. A guest is known by
`anonId` (at most 128 characters). Without either, or with an expired token, the answer has only the
flags that are the same for everybody. Read a missing flag as `false`, and a missing experiment as "use the
default". Drafts and stopped experiments are missing.

The keys are public: do not name a flag after a secret.

## Exposures

`POST /api/v1/experiments/{key}/exposure` with `{"variant": "b", "anonId": "..."}` answers
`204 No Content`. A visitor counts once per experiment, with the first variant. Sending it
again changes nothing. Only the variant that `GET /features` answers for this visitor is
accepted, so nobody can count for another one.

A customer is counted only while the [privacy preferences](privacy.md#preferences) `analyticsTracking` and `dataProcessing` are on. Without it
the answer is also `204`, and the customer still gets the variant. For a guest, send exposures only
after the visitor accepted analytics. Exposures are deleted after a year.

| Error | When |
|---|---|
| `400 VALIDATION_ERROR` | no `variant`, or nobody knows who the visitor is: a guest without `anonId`, or an expired token |
| `404 NOT_FOUND` | no running experiment has this key |
| `409 VARIANT_MISMATCH` | the visitor has another variant, for example since signing in. Load `GET /features` again |
| `429 RATE_LIMIT_EXCEEDED` | more than `RATE_LIMIT_EXPOSURE_MAX` (60) per `RATE_LIMIT_EXPOSURE_WINDOW_SEC` (60) for a customer, or for one address of guests |

The visitor is stored as a keyed hash of the account or the `anonId`. A guest who signs in
counts as another visitor.

## How visitors are divided

Nothing is stored to decide. SHA-256 over the store, `flag` or `experiment`, the key and
the visitor gives a number that is spread evenly. A flag is on when the number modulo
10,000 is below `rolloutBps`. A variant is picked by the number modulo the sum of the
weights. This means:

- The same visitor always gets the same answer, on every server and after every release
  (`internal/experiments/assign_test.go` has fixed vectors).
- Raising `rolloutBps` from 1000 to 2000 keeps the first 10% and adds another 10%.
- Two experiments, two flags and two stores divide the visitors independently of each other.
- Another key divides the visitors anew.

## Staff

| Endpoint | Permission |
|---|---|
| `GET /api/v1/admin/features`, `GET /api/v1/admin/experiments` | `settings:read` |
| `PUT /api/v1/admin/features/{key}`, `PUT /api/v1/admin/experiments/{key}` | `settings:write` |

A key has at most 64 lower-case letters and digits, separated by `-`, `_` or `.`. `PUT` creates or
replaces; there is no delete. Lists are `{"data": [...]}`, sorted by key. Changes are in the audit log with
the new values.

**Flag:** `{"enabled": true, "rolloutBps": 10000, "description": "..."}`. `enabled` and
`rolloutBps` (0 to 10000) are required; `description` has at most 500 characters. The answer adds
`key` and `updatedAt`.

**Experiment:** `{"status": "running", "description": "...", "variants": [{"key": "a",
"weight": 50}, {"key": "b", "weight": 50}]}`. `status` is `draft`, `running` or `stopped`.
There are 2 to 10 variants with different keys and weights from 1 to 10000. The answer adds
`key`, `createdAt`, `updatedAt` and to each variant `exposures`, the number of visitors who saw
it.

The variants (keys, weights and order) cannot change while the experiment is running, or once a visitor
was counted, whatever the status: `409 EXPERIMENT_LOCKED`. Other weights would move visitors to another
variant and mix the counts of two experiments. Create one with another key instead. Status and
description can always change; an experiment that runs again gives everybody their old variant.

## In the backend

```go
on, err := experimentsSvc.FlagOn(ctx, tenantID, "new-shipping-form", experiments.Customer(userID))
```

It is `false` for a flag that does not exist, and while `EXPERIMENTS_ENABLED` is off.
