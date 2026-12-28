# ADR-013: Domain events are stored in the transaction of their change

**Status:** Accepted
**Date:** 2026-12

## Context

Mail, pushes, in-app notifications and webhooks follow from a change, for example a paid order. When the
event is stored after the commit and the process ends in between, the change exists and nobody is told.
When messages are sent inside the transaction, they can announce a change that is rolled back.
Migration 000047 (2026-10) had already made `domain_events` an outbox, but events were still stored after
the commit.

## Decision

- `events.Bus.Record` stores the event through the transaction of the change. Orders, payments, shipments
  and returns do this.
- After the commit, `DispatchLogged` gives the event to the webhook scheduler, the in-app notifications and
  the queues for mail and push. The request does not fail when this fails.
- `dispatched_at` is set when all of them succeeded. The outbox relay of the worker repeats the others.
- Every receiver knows the event id and ignores a second time.
- Price and stock changes of products are the exception. They are stored after the commit, and one that
  cannot be stored is logged. Only webhooks use them, so a store without an active endpoint has none
  of changes in the admin area.

## Consequences

- **Positive:** A change is never without its event, and no event tells about a change that did not happen.
- **Positive:** An outage of Redis of less than a day (`OUTBOX_RELAY_MAX_AGE_SEC`) delays messages and does not
  lose them.
- **Negative:** A failure to store the event fails the change.
- **Negative:** Delivery is "at least once". Receivers of webhooks must accept a repeated event.
- **Negative:** Tasks that are already queued are lost with the data of Redis (`docs/ops/DISASTER_RECOVERY.md`).
