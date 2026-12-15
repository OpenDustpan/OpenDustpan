# 418. Execution settings for a preview

Status: accepted · 2026-12-15. Records decisions of the project owner on [RFC 145](../rfc/0145-one-environment-per-operation.md).

Changes:

- Extends ADR 353 decision 4: select the execution settings before a preview.
- Extends ADR 411 decision 2: only execution settings can come from the proposed revision.
- Extends ADR 413 decision 2: a choice of execution settings grants no credential access.

## Context

A team may want to test a new image before merge. A sole operator may want
each eligible preview to use the proposed settings without a second person.
An approval of a commit alone misses a change to an external profile.

## Decision

1. **Three modes (owner).** The administrator selects a mode for the unit.
   These names describe behaviour.
   - Trusted (default) uses the trusted settings.
   - Approval lets an eligible reviewer choose trusted settings or explicitly
     approve the displayed proposed settings for this preview.
   - Automatic uses the proposed settings without an extra approval for
     that choice. It requires explicit configuration. The number of users
     never changes the mode.
2. **Independent checks (owner).** Each mode retains trusted policy, platform
   limits, fork restrictions and the credential rules of ADRs 409 and 413.
   An enabled sensitive-path rule can still require a preview approval.
   A preview never authorises an apply. Automatic execution records the rule
   that permitted it. It creates no signature for the author.
3. **The object of approval (owner).** Bind the source head and the choice
   to a deterministic digest of the effective operation and context. Include
   target, directory, commands, image digest, pool and identity. Record the
   applicable policy and settings revisions. Before dispatch, resolve again
   and evaluate current policy. A new head or material change voids approval.
   Ignore descriptive edits and routine rotation with unchanged authority.
   Where equivalence is unknown, require a new decision. An opaque key alone
   cannot prove its own permissions.
4. **Trusted users (owner direction).** Allow a trusted policy to exempt a
   named class of users from its own extra approval. Record the principal,
   rule and reason. Keep all independent requirements. An exemption grants
   no right to sign one's own review.

## Consequences

ADR 225 decision 4 scopes an exemption to one default at `change.planned`.
A preview needs the equivalent scope at `change.plan`. A break-glass pass
under ADR 373 works only where expressly accepted. This decision adds no
emergency route. A future change must define that scope before use.
