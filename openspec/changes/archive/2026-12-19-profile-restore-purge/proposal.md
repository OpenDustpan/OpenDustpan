Issue: #1011.

## Why

**Persona: platform engineer.** A platform engineer deletes the profile
`payments/aws-prod` by mistake, or deletes it while `payments/app` still
imports it. Today the delete frees the name at once, keeps the revisions and
the data key for ever, and no route brings the profile back or removes it. The
user path:

1. `DELETE /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}`.
   - Another live profile imports or reads it: 409 `profile.in-use`. The
     message names each referrer with its revision. The one command that
     helps: save each referrer without the read, then delete again.
   - Deletion protection is on: 409 `profile.deletion-protected`. The one
     command that helps: `PATCH .../profiles/{profile}/settings` with
     `{"deletionProtection": false}`.
   - Else 204. The audit entry holds the end of the recovery window
     (`purgeAfter`).
2. `GET /api/dustpan/v1/namespaces/{namespace}/deleted-profiles` lists the
   deleted profiles with their ID, name, delete time and `purgeAfter`.
3. `POST .../profiles/{prf-ID}/restore` brings the profile back with its ID,
   revisions, settings and data key.
   - A name in place of the ID: 400 `profile.invalid`. The one command that
     helps: `GET .../deleted-profiles` to read the ID.
   - Unknown, purged or past the window: 404 `profile.not-found`.
   - A live profile holds the name: 409 `profile.conflict` that names the
     live profile. The one command that helps: delete that profile first.
   - The profile reads a profile that is not live: 409 `profile.conflict`
     that names it. The one command that helps: restore that profile first.
4. After the recovery window (30 days by default, the soft-delete retention
   of the units) the purge schedule deletes the profile, its revisions, its
   reads and its data key in one transaction. The audit entries stay. An open
   of the profile then answers 404.
5. `GET` and `PATCH .../profiles/{profile}/settings` read and set the
   deletion protection.
6. The notifications `profile.deleted` and `profile.restored` tell the
   administrators of the namespace.
7. `docs/reference/profiles-api.md`, section "Backups and deletes", walks
   each step.

No console screen and no CLI command change in this change.

## Evidence

- (read only) `pkg/profile/store.go` on the base branch: `Delete` frees the
  name and keeps the revisions; the port has no restore and no purge:
  `rg -n "Restore|Purge" pkg/profile/store.go` answers nothing.
- No route restores or purges a profile:
  `rg -n "restore|settings|deleted-profiles" internal/api/profile/routes.go`
  answers nothing.
- No sentinel for a profile in use: `rg -n "ErrInUse" pkg/profile` answers
  nothing.
- The data key of a profile is in `secret_keys` under the scope
  `<namespace>` and the profile ID (`secret.NewScope(ns, string(id))` in
  `pkg/profile/service.go` `scopeOf`), the same database as the profile rows,
  so one transaction can delete both.
- The unit sweep runs as the subject `@server`
  (like `pkg/dustpan/sweep.go` `scheduledSweepEntry`); a new sweep runs as a
  housekeeping principal (ADR 370 decision 2, ADR 394 decision 2).

## What changes

- `pkg/profile`: `ErrInUse` with `*InUseError`, `ErrDeletionProtected`,
  `Profile.DeletionProtection`, `Deletion`, `Deleted`, `DeletedFilter`,
  `DeletedPage`, `Settings`, `DeletedRetention`; the store port gets
  `Restore`, `ListDeleted`, `Expired`, `Purge` and `SetSettings`, and
  `Delete` takes the end of the window; conformance cases first, then the
  SQLite and PostgreSQL adapters, both baselines, the backup column lists
  and the portable spec.
- `pkg/profile` service: `Delete` refuses a profile in use and a protected
  profile with an audit entry; `Restore`, `ListDeleted`, `SetSettings`;
  `Config.Retention` from `--soft-delete-retention`.
- The purge schedule `profile.retention-expiry`, as the housekeeping principal of
  the purpose `profile-purge`, with the new action `profile:purge` in the
  namespace role `housekeeping-profile-purge`.
- The routes, the error codes, the notification types, the docs page and an
  e2e step.

## ADR check

- ADR 202 decision 9 (not owner-tagged; Changed by ADR 222, 224, 225 on
  decisions 6 and 7 and ADR 341 on decision 2, none on decision 9; Current
  rule: this ADR with ADR 222, 224, 225, 341): "**Delete** is a soft delete
  with a recovery window of 30 days, as for a unit (ADR 47, ADR 153). It fails
  with `profile.ErrInUse` while a profile imports it, an attachment names it,
  or a job that is not terminal reads it. **Deletion protection**, a setting
  of the profile, makes each delete fail until a person with
  `profile:manage` turns it off." "**Restore** brings back a deleted profile
  within the window." The change does each. Attachments and jobs do not exist
  yet; their checks come with them.
- ADR 202 decision 1 (not owner-tagged): "The final delete of a profile
  deletes its data key in the same transaction (ADR 23 decision 5)." The purge
  deletes the row of `secret_keys` of the scope in the transaction of the
  purge.
- ADR 23 decision 5 (not owner-tagged; Changed by ADR 47, which extends it;
  Current rule: this ADR with ADR 41, 45, 47, 151, 217, 237): "The store
  deletes the data key of a stack in the same transaction as the final delete
  of the stack. ... A conformance test covers this." `testPurgeLeavesNothing`
  covers it for a profile.
- ADR 47 decisions 1 to 3 (owner answered retention: "Configurable, default
  to 30 days or something reasonable"; Changed by ADR 151 decision 3, ADR 153
  decisions 1 and 3, ADR 346 decisions 5 and 7; Current rule: this ADR with
  ADR 151, 153, 346): "Retention is configurable. The default is 30 days."
  The profile uses the setting `--soft-delete-retention` of the units, so one
  setting sets both windows. ADR 151 decision 3 is about the item keys of
  history items, which a profile does not have.
- ADR 153 decision 13 (not owner-tagged; Changed by ADR 210, 213, 248, 309;
  none on decision 13): "The recovery window of a unit is its retention
  period." The profile follows it. Decision 12 ("A purge before the end of the
  retention period (`unit:purge`)") has no profile counterpart in the issue;
  this change adds no early purge.
- ADR 203 decision 12 (not owner-tagged; Changed by ADR 210 decision 6: the
  replay record holds a keyed hash): the routes
  "`GET`, `PATCH /profiles/{profile}/settings` | `profile:read`,
  `profile:manage`" and "`POST /profiles/{profile}/clone`, `.../rename`,
  `.../restore` | `profile:write`, `profile:manage`, `profile:manage`".
  "The objects of a namespace that are not one profile are collections of the
  namespace", so the list is `GET .../deleted-profiles`. A restore addresses
  the profile by its `prf-` ID: a name of a deleted profile can be in use.
- ADR 370 decision 2 (owner): "The housekeeping that no person configures
  runs as a built-in service principal of its purpose." ADR 370 decision 3,
  changed by ADR 394 decision 1 (owner): "The creation of a namespace writes
  one stored grant on that namespace for each of the five roles that act
  inside a namespace". ADR 394 decision 2 (owner): "Each sweep has its own
  narrow action". The purge sweep is a new housekeeping purpose with its own
  action and a sixth namespace role; each namespace creation writes its grant.
  The count of five in ADR 394 decision 1 grows to six. The change does not
  edit the ADR; the report to the owner names the count.
- ADR 145 decision 5 (not owner-tagged; Changed by ADR 146, 197, 203, 204,
  241 that extend it): notification types are a catalog. The change adds
  `profile.deleted` and `profile.restored`.
- ADR 362 decision 1 (owner): a stored reference is the stable ID. The
  restore and the purge address the profile by its ID.
- ADR 322: the baselines change in place. No migration.
- ADR 250: hostile tables at the store, the service and the HTTP layer.

## Open questions

none

Considered: (1) the error of a protected delete: a new code
`profile.deletion-protected` (409), so a client can tell it from a stale read
(`profile.conflict`); (2) a restore of a profile whose newest revision reads a
deleted profile: refused with `profile.conflict` that names the read, so a
live profile never reads a deleted one and the delete check stays true; (3) a
purge of a profile that an old revision of another profile reads: the purge
deletes those reads, because the referrer index only answers newest revisions
and the document text keeps the name; (4) the retention: the setting of the
units, because ADR 202 says "as for a unit" and ADR 47 makes it configurable;
(5) the principal of the purge: a housekeeping principal, because ADR 370
decision 2 is the current rule and the unit sweep predates it; (6) the
adversarial second pass with a model of another provider was not available to
this agent; the reviewer runs it.
