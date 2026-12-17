# 419. Registry version transitions and grants

Status: accepted · 2026-12-16. Decided by the project owner on 16 December 2026.

Changed by:

- ADR 422 changes decision 1: a provider or a module version cannot be yanked.

Changes:

- Extends ADR 345 decision 1: defines the actions, grants and protocol behavior of each state.

## Context

A namespace administrator needs to discourage new use of a version, keep
an existing pin working or stop every download of a harmful version.

## Decision

1. **States (owner, 2026-12-16).** Providers, modules and Pulumi plugins use the four
   states of ADR 345. Published and deprecated versions remain in the index
   and downloadable. Warn about deprecation where the protocol supports it.
   A yank sets the state to `retracted`. The version leaves the index and
   pinned downloads still work. A revoke sets the state to `revoked`.
   The version leaves the index and a download returns HTTP 409.
2. **Transitions (owner, 2026-12-16).** A published version can become deprecated,
   retracted or revoked. A deprecated version can become retracted or
   revoked. A retracted version can only become revoked. Revocation is
   final. Repeating an action in its target state succeeds without a second
   audit entry. A reverse move and a move out of `revoked` fail and write
   one refused audit entry.
3. **Grants (owner, 2026-12-16).** A state change requires `registry:manage` on the
   namespace. Listing releases and signing keys and showing a release
   require `registry:read`. Adding or removing keys still requires
   `registry:manage-keys`.
4. **Listing (owner, 2026-12-16).** The management list shows published and deprecated
   versions by default. With `--include` it also shows retracted and revoked
   versions.

## Consequences

The release record stays available for inspection in every state. Clients
that hold an old index can still request an archive, so each download
checks the state.
