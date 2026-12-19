Issue: #1005.

## Why

**Persona: platform engineer.** A platform engineer keeps shared values in
`shared/tags` and imports it from `payments/aws-prod`. Today a save accepts an
import of a profile that does not exist, an import that the author cannot
open, and an import that makes a cycle. The engineer finds out only at the
first open, often in a job. The user path:

1. `POST /api/dustpan/v1/namespaces/{namespace}/profiles` or
   `POST .../profiles/{profile}/revisions` with a document that imports
   `shared/tags`.
2. Each refusal answers at the save, names the read, and writes an audit entry:
   - an unknown profile, tag or revision: 400 `profile.invalid`. The one
     command that helps: `GET .../profiles` to list the names.
   - a computed name in `profiles[...]`: 400 `profile.invalid`. The fix: write
     the name as a string literal.
   - a new read without `profile:open` on the profile that it reads: 403
     `access.denied`. The fix: a grant of a role with `profile:open`.
   - a cycle: 422 `profile.import-cycle`, with the cycle, for example
     `b -> a -> b`. The fix: remove one import of the cycle.
   - a chain deeper than 16 levels: 422 `profile.limit`, with the chain.
3. The docs page `docs/reference/profiles-api.md`, section "Imports and reads
   of other profiles", lists each refusal.

No console screen and no CLI command change.

The save also stores the reads of each revision as profile IDs. The store
answers the referrers of a profile: the live profiles whose newest revision
reads it. Restore, purge, the taint over referrers and a later
`GET .../referrers` read this index.

## Evidence

- (read only) `pkg/profile/document_check.go` `checkImports` checks only the
  count and the name form on main.
- `ErrImportCycle` exists on main (`pkg/profile/profile.go`), but only the
  open returns it: `rg -n "ErrImportCycle" pkg/profile --type go -g '!*_test.go'`
  answers `profile.go` and `open_resolve.go` only.
- No store method answers referrers on main: `rg -n "Referrers" pkg/profile`
  answers nothing.

## What changes

- `pkg/profile`: the document check refuses a read of another profile that is
  not a string literal (`profiles[...]`, `imports[...]`, the items of
  `imports` with `@<tag>` or `@<number>` and the `at` key).
- `pkg/profile` service: `Create` and `Save` resolve each read to a live
  profile and a revision, check `profile:open` on each new read, and refuse a
  cycle and a depth above 16. Each refusal writes an audit entry.
- `pkg/profile.Store`: `Revision.Reads` and `Referrers`, with conformance
  cases first, then the SQLite and PostgreSQL adapters, the table
  `profile_references` in both baselines, `backup.Tables` and the portable
  spec.
- The docs page and an e2e step.

## ADR check

- ADR 201 decision 3 (not owner-tagged; Changed by ADR 222 decisions 4, 8
  and 11, ADR 224, ADR 226, ADR 228, ADR 241, ADR 286, ADR 413; none of them
  changes decision 3, Current rule: this ADR with those): "A cycle of imports
  or of `profiles[...]` reads fails the save with `profile.ErrImportCycle`,
  which names the cycle. The open checks again, because a later revision of an
  import can make a cycle." "The name in `profiles[...]` and `imports[...]` is
  a string literal, with an optional `@tag` or `@number`. A computed name fails
  the save with `profile.ErrInvalid`." "The depth of imports is at most 16
  levels." The change does each.
- ADR 203 decision 4 (not owner-tagged; Changed by ADR 210, 222, 225, 241,
  286, 300, 353, 392, 413 on other decisions): "A direct open ... needs
  `profile:open` on the root profile and on each profile that the open
  evaluates". The issue reads it as: a save that adds an import needs
  `profile:open` on the imported profile. The change checks it for each new
  read. The object of `profile:open` stays the namespace: no grant on one
  profile exists yet (ADR 313 decision 3 decides its form; issue #1008 builds
  it).
- ADR 202 decision 9 (not owner-tagged; Changed by ADR 341 on decision 2
  only): "**Referrers** lists the profiles that import the profile or read it
  with `profiles[...]`". The index stores these reads. The route is out of
  scope.
- ADR 202 decision 3: tags. Only `latest` exists on main, so a read of another
  tag answers 400. The tags change makes such reads valid.
- ADR 391 and ADR 362 decision 1 (owner): a stored reference is the stable
  ID. `profile_references` stores profile IDs, never names.
- ADR 322: the baseline of each dialect changes in place. No migration.
- ADR 250: hostile tables at the store, the service and the HTTP layer.

## Open questions

none

Considered: (1) the error of an unknown import: `profile.ErrInvalid` (400),
because the name is a field of the document, as for every other document
check; (2) `profile:open` also for `profiles[...]` reads: yes, ADR 201
decision 3 says the open checks `profile:open` on each profile that it
evaluates, and an open evaluates both kinds; (3) a cycle through a pinned
revision (`a@1`): the walk follows the reads of that revision for the first
step and the newest revision after it, so it can refuse a save that an exact
walk would accept, never the reverse (fail closed); (4) the store index keeps
the reads of every revision, so a restore or a rollback does not need to parse
documents again.
