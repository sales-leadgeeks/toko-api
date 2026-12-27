# ADR-012: Loyalty balances per tenant

**Status:** Proposed (the data step waits for the operator, OP-08)
**Date:** 2026-12

## Context

`loyalty_profiles` has one row per user (`user_id` is the primary key), and
`loyalty_rewards` has one catalog. A platform account can be a customer of several
tenants, while points, tiers and rewards are something each store grants and pays
for. ADR-005 makes the tenant the boundary for everything a store owns.

## Decision

Each store has its own loyalty balance, ledger and reward catalog:

- `loyalty_profiles` is keyed by `(tenant_id, user_id)`.
- `loyalty_transactions` and `loyalty_rewards` get `tenant_id`.
- Every query filters by the request's tenant. API paths and shapes do not change.

The change ships in three releases, so that each binary works with the schema
before and after its own release:

1. **Expand.** Add nullable `tenant_id` columns and a unique index on
   `(tenant_id, user_id)`, built concurrently. New rows carry the tenant; reads
   accept rows without one.
2. **Move the data.** Assign each existing balance to a tenant with the option
   chosen below, in batches, writing an `adjusted` ledger row wherever a balance
   is split.
3. **Contract.** Require `tenant_id`, replace the primary key and drop the reads of
   rows without a tenant.

Steps 1 to 3 are not started: no option can be chosen without looking at the
production numbers. `docs/ops/reports/loyalty_per_tenant_impact.sql` prints them
without changing anything.

### Options for existing balances

| Option | Rule | Fits when |
|---|---|---|
| A. Single home | The balance goes to the customer's only tenant, or to the default tenant | The report shows no customer with paid orders in several tenants |
| B. Follow the orders | Ledger rows that name an order go to that order's tenant; the rest is split by the amount spent in each tenant | Several tenants are active and most ledger rows name an order |
| C. Copy | Every tenant the customer belongs to gets the full balance | Goodwill matters more than cost; it creates points |

Option A is recommended when section 2 of the report is empty, otherwise option B.

## Consequences

- **Positive:** A store controls and pays for its own points and rewards.
- **Positive:** Loyalty follows the same tenant rule as every other customer record.
- **Negative:** A customer of two stores sees two balances.
- **Negative:** Until step 3, code has to handle rows without a tenant.
- The earning rules, tiers and referrals of item A6 store their tenant from the
  start, so they need no later change.

## Until the data step

The loyalty program (`LOYALTY_PROGRAM_ENABLED`) works with the balances as they are:
one per person, shared by all stores. Its rules, the points of each order
(`loyalty_order_points`), referral codes and referrals belong to a store. That means:

- An order earns by the rules of the store that delivered it. The points go to the one
  balance and can be spent in every store.
- Lifetime points add up over all stores, so buying in one store raises the tier in
  another. Each store applies its own thresholds to that number.
- A refund in one store takes its points from the shared balance. Points that were
  already spent are owed, and are taken from the next points of any store.
- The limit on referral rewards counts per store.
- Every ledger row the program writes names its order or referral, and so its store.
  Option B can move these rows without a guess.

Because one store could give points that another has to pay for, only the stores in
`LOYALTY_PROGRAM_STORES` can run a program; without that setting it is the default store.
With one such store none of the above is visible. Finish the data step (OP-08) before
adding a store that does not belong to the same owner.
