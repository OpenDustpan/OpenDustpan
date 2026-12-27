# 473. Allow the namespace ID for publishing and installs

Status: accepted · 2026-12-27. Decided by the project owner on 27 December 2026.

Changes:

- Changes ADR 269 decision 4: a namespace can also use its ID.

## Context

A namespace such as `Team_A` cannot use its name in a private provider or
module address. [RFC 153](../rfc/0153-registry-namespace-ids.md) considers
how to publish and install without renaming the namespace.

## Decision

1. **Namespace ID (owner, 2026-12-27).** “Allow the namespace ID for publishing and installs”.

## Consequences

The existing immutable ID works even if the namespace name falls outside
the registry-safe subset. A safe name still works. The configured host and
the authorization rules stay the same. No extra slug needs to be allocated.
