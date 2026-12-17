# 422. OpenTofu providers and modules have no yank

Status: accepted · 2026-12-17. Records the decision of the project owner of 16 December 2026.

Changes:

- Changes ADR 419 decision 1: a provider or a module version cannot be yanked. Deprecate and revoke stay.

## Context

ADR 419 lets an administrator yank a version: the version leaves the index,
and a pinned download still works. For OpenTofu this is not true. OpenTofu
reads the version list of a provider or a module before each download. The
list leaves out a retracted version, so `tofu init` with an exact pin fails
after a yank. A test with the real OpenTofu CLI (versions 1.10, 1.11 and 1.12)
showed this: the CLI stops at the version list and never asks for the
download document.

The owner, 16 December 2026: "As for OpenTofu, then we don't support yanking
versions then. If we can't support the feature, kill it."

## Decision

1. **No yank for OpenTofu (owner, 2026-12-16).** The server refuses a yank
   (a move to `retracted`) of a provider or a module version. The answer has
   the stable error code `registry.yank-unsupported`. The refusal writes one
   denied audit entry, as the other refused moves of ADR 419 do.
2. **Deprecate and revoke stay (owner, 2026-12-16).** A provider or a module
   version can still be deprecated and revoked, with the transitions of
   ADR 419.
3. **Pulumi plugins keep the yank (owner, 2026-12-16).** The decision is for
   OpenTofu only. A Pulumi plugin version can still be yanked, as ADR 419
   says.

## Consequences

The release record keeps four states for every kind, so the store and the
list keep one model. A provider or a module never reaches `retracted` through
the API. No tag shipped a retracted provider or module, so no stored row needs
a change.

The e2e test of the yank and the revoke of a Pulumi plugin stays a direct
HTTP test. The command `pulumi plugin install --server` sends no token to a
custom plugin server, so the real Pulumi CLI cannot download a private plugin
yet. RFC 137 holds that open question.
