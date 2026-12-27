# ADR-016: Flags and experiments assign visitors by hash

**Status:** Accepted
**Date:** 2026-12

## Context

Stores want to give a feature to a share of their visitors and compare variants. A visitor must get the
same answer every time, on every server, also as a guest. An outside service would receive data about
visitors and add a dependency to every page.

## Decision

- The assignment is computed and not stored: SHA-256 over store, kind, key and visitor gives a fixed
  position (`internal/experiments/assign.go`). A flag is on below its rollout; a variant is picked by weight.
- Flags and experiments are rows of a store that staff change with `settings:write`.
- The browser reports when a visitor saw a variant. The first time is counted, under a keyed hash and only
  for customers who agreed to statistics.

## Consequences

- **Positive:** No lookup and no write to decide. Raising a rollout keeps everybody who had the feature.
- **Positive:** Experiments are independent of each other and of other stores.
- **Negative:** A change of the hash moves visitors of running experiments. Fixed examples in the tests guard it.
- **Negative:** A guest who signs in is another visitor and can get another variant.
- **Negative:** The API counts who saw what. Comparing orders per variant is not built.
