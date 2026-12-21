# 418. Execution settings for a preview

Status: accepted · 2026-12-15. Records decisions of the project owner of 15 December 2026 on [RFC 145](../rfc/0145-one-environment-per-operation.md).

Changed by:

- ADR 438 extends decision 5: the action that sets the preview mode is `unit:manage`.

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
   These names describe behavior.
   - Trusted (default) uses the trusted settings.
   - Approval lets an eligible reviewer choose trusted settings or explicitly
     approve the displayed proposed settings for this preview.
   - Automatic uses the proposed settings without an extra approval for
     that choice. It requires explicit configuration. The number of users
     never changes the mode.
2. **Independent checks (owner).** Each mode retains trusted policy, platform
   limits, fork restrictions and the credential rules of ADRs 409 and 413.
   A future sensitive-path rule can still require a preview approval.
   A preview never authorizes an apply. Automatic execution records the rule
   that permitted it. It creates no signature for the author.
3. **The object of approval (owner).** Bind the source head and the choice
   to a deterministic digest of the effective operation and context. Include
   target, directory, commands, image digest, pool and identity. Record the
   applicable policy and settings revisions. Before dispatch, resolve again
   and evaluate current policy. A new head or material change voids approval.
   Ignore descriptive edits. Where equivalence is unknown, require a new
   decision. An opaque key alone cannot prove its own permissions.
4. **Trusted users (owner).** Allow a trusted policy to exempt a named class
   of users from its own extra approval. Record the principal, rule and
   reason. Keep all independent requirements. An exemption grants no right
   to sign one's own review.
5. **Who sets the mode (owner, 15 December 2026).** A named action on the
   unit sets the mode. The mode is a stored value with who set it and when.
   Each change writes an audit entry. The API returns the effective mode
   and its origin. A branch never sets the mode.
6. **Forks and authors without a grant (owner, 15 December 2026).**
   Automatic mode never applies to a fork, or to an author without a stored
   grant on the unit. Such a source waits for approval mode, with a record.
7. **The ambient identity of a preview (owner, 15 December 2026).** A
   preview of an untrusted ref runs only with an identity that carries the
   equivalent of "allowed for untrusted previews" (ADR 413 decision 2), or
   with no identity. The default service account of the pool is never a
   fallback for such a preview.
8. **A static secret (owner, 15 December 2026).** Each change of a static
   secret value is material and voids consent. Only a change that the server
   can compare keeps consent.

## Consequences

ADR 225 decision 4 scopes an exemption to one default at `change.planned`.
A preview needs the equivalent scope at `change.plan`. A break-glass pass
under ADR 373 works only where expressly accepted. This decision adds no
emergency route. A future change must define that scope before use.

ADR 417 decision 4 limits the fields that a proposed revision can change.
So the pool and the identity in the digest of decision 3 always come from
the trusted source.
