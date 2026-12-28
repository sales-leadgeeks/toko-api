# ADR-006: Pluggable Payment Provider Interface

**Status:** Accepted
**Date:** 2024-03

## Context

Indonesia's payment landscape requires supporting multiple gateways (Midtrans, Xendit, and potentially others). Each gateway has different APIs, webhook formats, and status nomenclature.

## Decision

Define a **`payment.Provider` interface** with methods `CreateIntent` and `VerifyWebhook`. Each gateway implements this interface:

- `payment.Midtrans` — Snap token flow, notification webhook.
- `payment.Xendit` — Invoice creation, callback webhook.
- `payment.Midtrans{Stub: true}` — deterministic stub for integration tests.

The active provider is selected at startup via `PAYMENT_PROVIDER` env var. Webhook handlers dispatch based on the `{provider}` URL parameter.

`VerifyWebhook` authenticates the callback with the provider's own secret (Midtrans server key, Xendit callback token) and reports which payment it is about: `PaymentRef` for a provider that names the payment (Xendit invoice id, stored as `payments.intent_token`), or only the order id for one that does not (Midtrans), in which case the order's latest payment is meant.

Shared concerns:
- Redis-based replay protection prevents double-processing of webhook callbacks.
- Idempotent payment intent creation via the `Idem` middleware.

## Consequences

- **Positive:** Adding a new gateway means implementing one interface — no checkout/order changes.
- **Positive:** The stub provider enables full checkout integration tests without network calls.
- **Negative:** Status normalisation (`normaliseMidtransStatus`, `normaliseXenditStatus`) must be maintained per provider.
- **Negative:** Provider-specific fields (e.g., Midtrans `snap_token`) leak into the generic response; kept behind nullable fields.

## Updates

- 2026-10: Refunds are optional interfaces next to `Provider`: `RefundProvider`, and `RefundLookupProvider`, which asks
  the gateway about a refund whose outcome is unknown.
- 2026-10: A Redis lock per order keeps two requests from creating two intents.
- 2026-12: Each gateway has its own circuit breaker ([ADR-009](009-circuit-breaker-resilience.md)).
- 2026-12: A Midtrans callback is about the payment with its `order_id` in `payments.provider_reference`, not about the
  latest one: an order can have several links.
