# 417. Sources of execution settings

Status: accepted · 2026-12-15. Records decisions of the project owner of 15 December 2026 on [RFC 145](../rfc/0145-one-environment-per-operation.md).

Changed by:

- ADR 438 changes decision 3: the pinned branch of the execution settings can be a branch with no protection.
- ADR 438 extends decision 2: the file, its fields and the action for each selector.

Changes:

- Extends ADR 411 decision 4: select the source of execution settings independently of the rules.

## Context

A platform team can manage rules centrally while an application team keeps
its execution settings in Git. A standard project needs no extra file.

## Decision

1. **Defaults (owner).** Supply a standard image and preparation for each
   supported tool. Preserve the unit, directory and pool defaults. Allow
   custom images, commands and timeouts within the platform limits.
2. **Separate sources (owner).** The unit can select a profile or the
   repository for execution settings. Select the source of rules separately
   under ADR 411. Use one source per category. Never merge competing sources
   or fall back if an explicit source is missing. Administrators control the
   selectors and limits outside the revision under review.
3. **Provenance (owner).** Show effective settings and their origins. Read
   trusted repository settings at a protected revision through the forge.
   Pin profile revisions. Resolve settings without opening credentials.
   A proposed execution file can run only under ADR 418. Rules always come
   from the trusted source.
4. **The fields of a proposed revision (owner, 15 December 2026).** A
   proposed revision can change only the image, the commands of the
   operation kind and the timeouts. The pool, the identity, the network
   access and the credential references come only from the trusted source,
   in every mode.

## Consequences

Record stable references and revisions for audit. Keep secret values out
of the comparison and the decision record. A request cannot grant itself
access to a pool or identity.
