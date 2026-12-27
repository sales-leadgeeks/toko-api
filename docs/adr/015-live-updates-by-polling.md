# ADR-015: Live updates are server-sent events from a polling watcher

**Status:** Accepted
**Date:** 2026-12

## Context

Customers want to see the status of an order and new support messages without loading the page again. The
updates go in one direction. An order is changed by many parts: checkout, payment callbacks, staff, the
expiry job, the courier tracking.

Options:

- WebSocket: two directions, and a protocol that proxies and the sign-in must support.
- Server-sent events with a broker (Redis pub/sub or `LISTEN/NOTIFY`): every writer has to announce its
  change, and a message that is lost is lost.
- Server-sent events with polling.

## Decision

Use server-sent events. One `stream.Watcher` per process and kind reads the state of all watched rows with one
query, every two seconds for orders and every second for tickets, only while somebody watches. A stream
starts with the current state, so nothing is missed between two connections. Clients read it with
`fetch`, because `EventSource` cannot send the bearer token.

Streams are limited to five per person and a quarter of `HTTP_MAX_INFLIGHT` per process, and end after 15
minutes (5 for staff).

## Consequences

- **Positive:** Every change is seen, whoever makes it. No writer knows about streams, and Redis is not needed.
- **Positive:** The load on the database depends on the number of processes, not of streams.
- **Negative:** An update comes up to two seconds late, and a state that lasts shorter can be skipped.
- **Negative:** Each stream holds a connection and a request slot of the server.
