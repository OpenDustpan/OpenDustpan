---
version: 12
---

Issue: #906.

## Why

**Persona: namespace administrator.** A namespace administrator gives short-term access: a contractor for two weeks, an on-call engineer for one night. Today a grant has no end time. The administrator must remember to revoke it, and a forgotten grant keeps its access.

The access limits of #906 are already on main (see "What main already does"). This change adds the other half of #906: an optional `expiresAt` on a grant, checked on each call and ended by a sweep.

The user path this change must make work:

1. **Docs page.** Open `docs/guides/roles-and-grants.md` and read the section on grant expiry.
2. **API.** `POST /api/server/namespaces/{namespace}/grants` with `subject`, `role` and `expiresAt`. The answer holds `expiresAt`.
3. **API.** After `expiresAt`, a call that only that grant allowed gets 403.
4. **API.** `GET /api/dustpan/v1/namespaces/{namespace}/access-review` shows the grant with `effectiveUntilMs` equal to its expiry.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Grant past expiresAt gives no access | 403 with access.denied; the access review shows the end time of the grant. Ask an administrator for a new grant. | `GET /api/dustpan/v1/namespaces/{namespace}/access-review` |
| expiresAt in the past or more than 366 days ahead | 400 with the grant body error that names expiresAt. | `POST /api/server/namespaces/{namespace}/grants` |

Evidence for the claims above:

- The issue asks for expiresAt on grants, enforced at check time and swept. Proof: #906 body: In: an optional `expiresAt` on a grant, enforced at check time and swept.
- ADR 313 decides expiry as the first grant condition. Proof: docs/adr/0313-grant-expiry-declared-edges-profile-objects-and-operator-imports.md decision 1: "Grant conditions: expiry first".
- No grant column or schema holds an expiry on main. Proof: grants table in internal/store/sqlite/migrations/0168_baseline.sql:320 and internal/store/postgres/migrations/0168_baseline.sql:439 has no expires column; `grantOf` (internal/api/server/access.go:158) has no expiresAt.

## What Changes

- The grants table gets the nullable column `expires_at_ms` (Unix milliseconds) in both baselines.
- The grant type and the grant input have the field `ExpiresAt *time.Time` on main, with every existing literal. The create route reads `expiresAt` and the grant answer writes it.
- The authorizer drops a grant past `ExpiresAt` on each check, with its own clock.
- A leased sweep ends each grant past its expiry with the revoke columns and writes one audit entry for each run.
- The sweep runs as the housekeeping principal of grant expiry (NEW purpose `grant-expiry`). It holds the role `housekeeping-grant-expiry` (NEW), which holds only the action `server:expire-grants` (NEW, family operator). The existing install step grants that role on `@server`. The sweep checks the action on `@server` before it ends a grant.
- The access review gives an expired grant `effectiveUntilMs` equal to its expiry.
- The docs page `docs/guides/roles-and-grants.md` gets a section on expiry, in the same pull request.

Out of scope:

- Access limits: main has them. No limit route, store or check changes.
- Other grant conditions as stored fields besides expiresAt.
- A change of the expiry of an existing grant.
- Console page rendering of expiry lives in the console repository.

Depends on:

- none

Builds on (not a change):

- #900

## Usability

Where the path still costs the person time or surprises them:

- A refused caller sees access.denied, not the word "expired". The access review shows the end time; the docs page names that one next step.
- Expiry uses UTC Unix milliseconds in the review and RFC 3339 in the grant answer, as the other times of each answer do.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The access-limit routes for each scope are served (`internal/api/server/gate_objects.go:140 (func gateObjectRoutes)`)
- The answer of an access limit is built (`internal/api/server/gate_objects.go:338 (func accessLimitOf)`)
- The access limits and the gates are stored by the gate store, which checks the fence of each write (`internal/store/gatestore/objects.go:36 (func checkFence)`)
- The gate configuration routes are served (`internal/api/server/gate_config.go:304 (func gateConfigRoutes)`)
- The check of the limits refuses a call with `gate.ErrLimited` (`pkg/gate/access.go:51 (func checkLimits)`)
- The SQLite grants table has no expiry column (`internal/store/sqlite/migrations/0168_baseline.sql:320`)
- The PostgreSQL grants table has no expiry column (`internal/store/postgres/migrations/0168_baseline.sql:439`)
- A grant input has Object, Role and Subject only (`pkg/access/service.go:332 (type GrantInput)`)
- A grant is created by the service (`pkg/access/service.go:358 (func Grant)`)
- The access check reads the grants of a principal on an object; the authorizer has no clock (`pkg/access/authorizer.go:626 (func heldActions)`)
- The reach check reads the grants of the subjects (`pkg/access/authorizer.go:360 (func reachGrants)`)
- A SQLite revoke keeps the row and sets `revoked_at_ms` and `revoked_by` (`internal/store/sqlite/access.go:358 (func RevokeGrant)`)
- A PostgreSQL revoke keeps the row and sets `revoked_at_ms` and `revoked_by` (`internal/store/postgres/access.go:352 (func RevokeGrant)`)
- The review row has `effectiveUntilMs` (`internal/api/server/review.go:631 (func reviewRowOf)`)
- The claim sweep is the model of a leased sweep for each namespace (`pkg/dustpan/claim_sweep.go:80 (func newClaimSweeper)`)
- The claim sweep has a durable schedule (`pkg/dustpan/claim_sweep.go:94 (func claimSweepSchedule)`)
- Each job schedule is registered in one list (`pkg/dustpan/schedules.go:116 (func jobSchedules)`)
- A housekeeping principal is recognized (`pkg/access/housekeeping_revoke.go:10 (func HousekeepingSubject)`)
- The grant and the grant input have `ExpiresAt` (`pkg/access/access.go:461 (type Grant)`, `pkg/access/service.go:336 (type GrantInput)`)
- The housekeeping purposes are one list in name order (`pkg/principal/housekeeping.go:102 (func HousekeepingPurposes)`)
- The install step writes the grant on `@server` of each purpose with an installation role, one time (`internal/store/sqlite/housekeeping_install.go:19 (func installHousekeepingGrants)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 223: Access limits: Cedar forbid policies for each scope** (owner-tagged: decision 1).

- Decisions that apply: 1 (current), 3 (current).
- Changed by: ADR 240 changes decision 4; ADR 313 extends; ADR 362 changes decisions 4 and 11. Chain to the end: ADR 240, ADR 313, ADR 362, ADR 297, ADR 354, ADR 363, ADR 301, ADR 333.
- Current rule: this ADR, with ADR 240, 313, 362.
- Quote: "Forbid only (owner). An access limit is one Cedar `forbid` policy. A limit set holds `forbid` policies only. The server refuses at save a policy with the effect `permit`, with `gate.ErrInvalid`."
- Quote: "After the grants. The `identity.Authorizer` checks the grants first."
- Effect: Main already implements the limits (see "What main already does"). This change adds no limit behavior. Expiry is checked with the grants, before the limits, so the order of decision 3 stays.
- Conflict: none.

**ADR 313: Grant expiry, declared edges, profile objects and operator imports** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "Grant conditions: expiry first"
- Quote: "other conditions go through Cedar access limits"
- Effect: The change adds expiry as the first grant condition, as a stored field. It adds no other condition.
- Conflict: none.

**ADR 394: Housekeeping grants follow each namespace, and each sweep has its own action** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current), 2 (current), 4 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "Each sweep has its own narrow action (owner, 2026-11-22)."
- Quote: "No role granted on `@server` holds a namespace action (owner,"
- Quote: "The install step still writes the grants on `@server`."
- Effect: The grant expiry sweep gets its own narrow action `server:expire-grants` (NEW) in the `server` family, and its own role `housekeeping-grant-expiry` (NEW) that holds only that action. The install step grants the role on `@server`. The role holds no namespace action and does not reuse `namespace:manage-access`. Decision 2 lists six actions; this change adds a seventh by the same rule and changes none of the six. The purpose has no namespace role, so decision 1 writes no new namespace grant.
- Conflict: none.

**ADR 52: Groups, roles, grants and the access-review export** (not owner-tagged).

- Decisions that apply: 11 (current).
- Changed by: ADR 67 changes decisions 1, 3 and 4; ADR 67 extends decision 10; ADR 70 changes; ADR 203 extends decision 10; ADR 212 extends decision 6; ADR 215 changes decisions 1 and 2; ADR 216 changes decision 5; ADR 222 supersedes decision 9; ADR 223 extends decision 10; ADR 223 supersedes decision 9; ADR 354 extends decisions 1, 3 and 4. Chain to the end: ADR 67, ADR 70, ADR 203, ADR 212, ADR 215, ADR 216, ADR 222, ADR 223, ADR 354, ADR 210, ADR 369, ADR 142, ADR 227, ADR 245, ADR 306, ADR 320, ADR 321, ADR 332, ADR 225, ADR 241, ADR 286, ADR 300, ADR 353, ADR 232, ADR 235, ADR 301, ADR 365, ADR 248, ADR 273, ADR 335, ADR 351, ADR 240, ADR 313, ADR 362, ADR 247, ADR 370, ADR 149, ADR 297, ADR 339, ADR 295.
- Current rule: this ADR, with ADR 67, 70, 203, 212, 215, 216, 222, 223, 354.
- Quote: "What a row holds. Each row names the principal or the group, the role, the object and the time of the grant."
- Effect: A grant row gains an optional expiresAt; the review shows the end time of an expired grant.
- Conflict: none.

**ADR 214: A user-facing feature needs its docs page in the same pull request** (not owner-tagged).

- Decisions that apply: 1 (current).
- Changed by: ADR 315 extends. Chain to the end: ADR 315.
- Current rule: this ADR, with ADR 315.
- Quote: "Docs in the same pull request. A pull request that adds or changes a feature that a person or a client can see adds or changes its page in the user documentation."
- Effect: Ships the docs page in the same pull request.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Does this change still build the access limits? No. Main has the limit objects, routes, store and the check (see "What main already does"). Product manager decision: the change keeps its ID and Issue #906, and its scope is the part of #906 that main does not have: grant expiry.
- Which grant conditions ship as grant fields? Only expiry; other conditions come through Cedar forbid limits (ADR 313 decision 1, ADR 223 decisions 1 and 2).
- Does the sweep delete a grant? No. It ends the grant with the existing revoke columns (`revoked_at_ms`, `revoked_by`), so the row, the history and the access review keep it. The end time is `expires_at_ms`, not the time of the sweep.
- Does the access check wait for the sweep? No. The authorizer compares `ExpiresAt` with its clock on each check, so a grant past its expiry gives no access before the sweep runs.
- Can a caller change the expiry of a grant? No. A grant cannot change on main (no update route). To change an expiry, revoke the grant and make a new one.
- Which bound applies to expiresAt? It must be later than the server time at create, and at most 366 days after it. Product manager decision: ADR 313 gives no bound; 366 days covers a yearly access review, and a longer grant has no expiry. A value out of bound answers 400 with the grant body error.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
