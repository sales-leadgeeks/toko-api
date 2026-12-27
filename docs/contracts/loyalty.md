# Loyalty Endpoints

> **Last Updated:** 2026-12-27

Points, tiers, rewards and referrals. All customer routes except `GET /loyalty/program`
need a signed-in customer and only show that customer's own data.

| Switch | What it turns on |
|---|---|
| `LOYALTY_PROGRAM_ENABLED` | The program: rules, earning, tiers from the rules, points taken back after refunds (sections 4 to 6) |
| `REFERRALS_ENABLED` | Referral codes and rewards (section 7). Needs the first switch |
| `LOYALTY_PROGRAM_STORES` | Which stores may run a program (tenant ids). Empty means the default store. All stores share the balance of a customer, so the operator names the ones that may add to it |
| `enabled` of the program | The program of one store. Staff set it (section 5) |

With a switch off, sections 1 to 3 work as they always did and nobody earns points.

## 1. Get Loyalty Profile

```http
GET /api/v1/loyalty/profile
Authorization: Bearer <token>
```

Returns the authenticated user's loyalty profile including current points, tier, and progress toward the next tier.

**Response:** `200 OK`

```json
{
  "user_id": "user-uuid",
  "points": 3500,
  "tier": "silver",
  "tier_progress": 50,
  "lifetime_points": 8200,
  "joined_at": "2025-06-15T08:00:00Z",
  "next_tier_threshold": 5000,
  "next_tier_name": "gold"
}
```

`next_tier_threshold` and `next_tier_name` are left out when there is no higher tier.

**Tier values:** `bronze` | `silver` | `gold` | `platinum`

**Tier thresholds.** While the store runs a program, the tier follows from
`lifetime_points` and the thresholds of that program, and a customer without a profile
gets an empty one instead of `404`. Without a running program the answer is the stored
profile. The default thresholds:

| Tier       | Minimum Points | Multiplier |
| ---------- | -------------- | ---------- |
| Bronze     | 0              | 1.0x       |
| Silver     | 1,000          | 1.25x      |
| Gold       | 5,000          | 1.5x       |
| Platinum   | 20,000         | 2.0x       |

---

## 2. List Loyalty Transactions

```http
GET /api/v1/loyalty/transactions?page=1&limit=20&type=earned
Authorization: Bearer <token>
```

Returns a paginated list of point transactions for the authenticated user.

**Query parameters:**

- `page` — page number (default: 1)
- `limit` — page size (default: 10, maximum: 100)
- `type` — filter by transaction type: `earned`, `redeemed`, `expired`, `adjusted`, `bonus`

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "txn-uuid",
      "user_id": "user-uuid",
      "type": "earned",
      "points": 150,
      "balance": 3500,
      "description": "Pembelian pesanan ORD-20251208-001",
      "reference_id": "order-uuid",
      "reference_type": "order",
      "created_at": "2025-12-08T10:00:00Z"
    }
  ],
  "meta": {
    "page": 1,
    "limit": 20,
    "total": 42,
    "total_pages": 3
  }
}
```

`reference_id` and `reference_type` are `null` when a row refers to nothing.

**Transaction types:** `earned` | `redeemed` | `expired` | `adjusted` | `bonus`

**Reference types:** `order` | `review` | `referral` | `promo` | `manual`

The program writes these rows. `points` of all rows of a customer add up to the balance.

| `type` | `reference_type` | When |
|---|---|---|
| `earned` | `order` | An order was delivered |
| `adjusted` | `order` | Goods of the order were refunded; negative |
| `bonus` | `referral` | A referral was rewarded |

---

## 3. Redeem Reward

```http
POST /api/v1/loyalty/redeem
Content-Type: application/json
Authorization: Bearer <token>
```

Redeems a reward from the loyalty catalog using the user's points.

**Request:**

```json
{
  "reward_id": "voucher-10k"
}
```

- `reward_id` — string, required. ID of the reward from the active catalog.

**Response:** `200 OK`

```json
{
  "success": true,
  "message": "Reward redeemed successfully",
  "remaining_points": 3000,
  "transaction": {
    "id": "txn-uuid", "user_id": "user-uuid", "type": "redeemed", "points": -500, "balance": 3000,
    "description": "Redeemed reward: voucher-10k",
    "reference_id": null, "reference_type": "promo", "created_at": "2026-12-27T08:00:00Z"
  }
}
```

Checking the balance, deducting the points and writing the ledger row are one database statement, so concurrent redemptions never spend a point twice.

**Idempotency-Key** (optional header, up to 200 printable ASCII characters, scoped to the customer and this endpoint): repeating the request with the same key spends nothing and returns the first redemption with `Idempotent-Replayed: true`. Using the key for another reward answers `422 IDEMPOTENCY_KEY_REUSED`.

**Error responses:**

- `400 BAD_REQUEST` with code `INSUFFICIENT_POINTS` — user has fewer points than the reward costs (`details: {required, available}`)
- `400 BAD_REQUEST` with code `INVALID_REWARD` — reward ID not found or inactive

---

## 4. Read the Program

```http
GET /api/v1/loyalty/program
```

Public, cached for 60 seconds.

```json
{
  "data": {
    "enabled": true,
    "earning": { "pointsPerAmount": 1, "amount": 1000 },
    "tiers": [
      { "name": "bronze", "minLifetimePoints": 0, "multiplierBps": 10000 },
      { "name": "silver", "minLifetimePoints": 1000, "multiplierBps": 12500 }
    ],
    "rewards": [{ "id": "7ab0...", "name": "voucher-10k", "description": "Voucher Rp10.000", "pointsCost": 500 }]
  }
}
```

A store that has not saved a program answers `enabled: false` with 1 point per
Rp1.000 and the four tiers of section 1. `description` can be `null`. `404
FEATURE_DISABLED` while the server switch is off. A store that may not run a program
always answers `enabled: false`.

## 5. Set the Program (staff)

`GET /api/v1/admin/loyalty/program` (`settings:read`) answers the same object with
`referral` and `updatedAt` (`null` until something is saved).
`PUT /api/v1/admin/loyalty/program` (`settings:write`) replaces the rules and answers
the saved program:

```json
{
  "enabled": true,
  "earning": { "pointsPerAmount": 1, "amount": 1000 },
  "tiers": [
    { "name": "bronze", "minLifetimePoints": 0, "multiplierBps": 10000 },
    { "name": "silver", "minLifetimePoints": 1000, "multiplierBps": 12500 }
  ],
  "referral": { "enabled": true, "rewardPoints": 250, "minOrderAmount": 50000, "holdDays": 14, "limit": 20 }
}
```

| Field | Rule |
|---|---|
| `enabled`, `earning`, `tiers` | required |
| `earning.pointsPerAmount` | 1 to 1000 |
| `earning.amount` | 1 to 1.000.000.000 |
| `tiers` | 1 to 4, lowest first. The first starts at 0, every other one above the one before it (at most 1.000.000.000) |
| `tiers[].name` | `bronze`, `silver`, `gold`, `platinum`: each at most once and in this order. The storefront and the database know no other names |
| `tiers[].multiplierBps` | 10000 (1x) to 100000 (10x) |
| `referral` | optional; left out, its rules stay as they are. Off until a store switches it on |
| `referral.rewardPoints`, `minOrderAmount`, `holdDays`, `limit` | 1 to 1.000.000, 1.000.000.000, 90 and 1000 |

Both answer `404 FEATURE_DISABLED` while the server switch is off and for a store that
may not run a program.

All numbers are integers. A wrong value is `400 VALIDATION_ERROR` with `details.field`,
for example `tiers.1.name`. The change is in the audit log with the old and the new rules.
Rewards are not edited here.

New rules apply to points given from then on. Points that were given stay, and the tier
of a customer follows the new thresholds at once.

## 6. How Points Move

The worker job `loyalty` (`JOB_LOYALTY_INTERVAL_SEC`, 300) does all of it, so points
appear some minutes after the delivery.

**Earning.** An order earns once, when it is `DELIVERED`, whoever set the status:

```
units  = floor((subtotal - discount) / amount)
points = floor(units * pointsPerAmount * multiplierBps / 10000)
```

Shipping and tax earn nothing. The multiplier is the one of the tier the customer had
before the order. Orders delivered before the program was switched on earn nothing.
Switching it off and on again is a new start: what was delivered in between, or was
waiting for the job when it was switched off, earns nothing either.

**Refunds.** A refund of a return takes points back in proportion to the goods money
that is returned:

```
kept = floor(earned * (goods - refunded) / goods)
```

An order never loses more than it earned. Refunds count for goods first, so refunding
the whole price of the goods takes all points back even when shipping is not refunded.
Points are also taken back while the store has the program switched off. Money that is
returned outside the return (for example in the dashboard of the payment provider) is
not in our books and takes no points back.

**Tiers.** `lifetime_points` rise with the points of an order and fall with its refunds.
Redeeming and referral rewards do not change them.

**Points that were already spent.** The balance never goes below zero. What a refund
could not take back is owed: it is taken from the next points the customer gets, before
they can be spent. The ledger shows it as an `adjusted` row of the refunded order.
Redeeming first takes back the points of refunds the job has not seen yet.

The customer gets an [in-app notification](notifications.md) for new points.

**One balance, rules per store.** A person has one balance and one number of lifetime
points for all stores of the platform, while each store has its own rules
([ADR-012](../adr/012-loyalty-per-tenant.md)). Points earned in one store can be spent
in another, and the same customer can be `silver` in one store and `gold` in another.

## 7. Referrals

```http
GET /api/v1/loyalty/referral
Authorization: Bearer <token>
```

```json
{
  "data": {
    "code": "K7MPQ2XA", "url": "https://shop.example/register?ref=K7MPQ2XA",
    "rewardPoints": 250, "minOrderAmount": 50000, "holdDays": 14,
    "pending": 1, "rewarded": 3, "limit": 20
  }
}
```

The first call makes the code: 8 random letters and digits without `0`, `1`, `I`, `L`
and `O`, unique in the store, never changed. `404 FEATURE_DISABLED` while the switch is
off or the store gives no rewards.

`POST /auth/register` takes the code as `referralCode`. Lower case and spaces around it
are fine. A code that is unknown, malformed or cannot be used is ignored, and the answer
does not say so. Only new accounts count: somebody who already has an account cannot be
referred.

**When the reward is given.** The first order of the new customer that meets all of this
counts:

- it was delivered at least `holdDays` ago;
- its goods, without what was refunded, are worth at least `minOrderAmount`;
- no return of it is open.

The customer who shared the code then gets `rewardPoints` and a notification. A refund
before that day means that the order does not count; a later order can. A refund after it
does not take the reward back. Set `holdDays` longer than the time customers have to
return goods. The reward is worth what the program says on that day.

**When there is no reward.** The referral is rejected for good when

| `reason` | Meaning |
|---|---|
| `same_email` | Both use the same mailbox. `name+x@...` counts as `name@...`, and dots in a Gmail address do not count |
| `same_phone` | They share a phone number: account, saved addresses or orders |
| `same_address` | The order went to an address the other customer saved or had orders sent to. Spelling such as `Jl.` and `Jalan` does not matter |
| `known_person` | The customer already got a reward for a person with this mailbox or phone number |
| `limit_reached` | The customer already got `limit` rewards |

The reason is for staff only. Customers see `pending` and `rewarded`, no names and no
rejections. A new customer who deletes the account stays counted in `rewarded`.

---

## Error Codes

| Code                | HTTP Status | Description                      |
| ------------------- | ----------- | -------------------------------- |
| `UNAUTHORIZED`      | 401         | Token tidak valid atau expired   |
| `NOT_FOUND`         | 404         | Profil loyalty tidak ditemukan   |
| `FEATURE_DISABLED`  | 404         | Fitur tidak aktif                |
| `VALIDATION_ERROR`  | 400         | Aturan program tidak valid       |
| `INSUFFICIENT_POINTS`| 400        | Poin tidak cukup untuk redeem    |
| `INVALID_REWARD`    | 400         | Reward tidak valid atau nonaktif |
