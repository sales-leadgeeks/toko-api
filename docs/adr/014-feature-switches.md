# ADR-014: Optional features are switched by environment variables

**Status:** Accepted
**Date:** 2026-12

## Context

The storefront is released separately from the API, and some features need a preparation, such as keys, a
bucket or text on a page. New features must be able to reach production without being used.

## Decision

- Each optional feature has a variable that is `false` by default (`internal/features`,
  `internal/config`). It holds for all stores of the installation.
- While a feature is off, its endpoints answer `404 FEATURE_DISABLED` (`features.Require`, `features.Only`), and
  answers that already existed do not change.
- `GET /storefront/config` lists the switches, so that the storefront hides what is off.
- Jobs of a feature run and do nothing while it is off.
- Feature flags that staff change per store and per share of visitors are something else: see
  [ADR-016](016-experiments-by-hash.md).

## Consequences

- **Positive:** Releasing and switching on are separate steps. Switching off needs no release.
- **Positive:** The storefront can be finished before or after the API.
- **Negative:** A change needs a restart, and some switches must be set for the API and the worker.
- **Negative:** Both states have to be tested (`internal/app/features_off_test.go`).
