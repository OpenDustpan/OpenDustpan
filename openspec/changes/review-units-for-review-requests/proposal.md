---
version: 1
---

Roadmap: none. The owner added review units to Milestone 5 on 2026-12-05 (ADR 405 decision 2).

## Why

**Persona: developer.** A Developer opens a review request and wants a temporary stack or workspace for it. The Developer wants the server to make it, plan it on each push and remove it at close, with no manual cleanup.

A review unit is an ephemeral unit that a review request starts and ends (owner, 2026-12-05). The change `ephemeral-units` owns the model, the expiry, the destroy path and `afterDestroy`. This change is the trigger only. It starts a unit of the origin `review-request`, updates it on each push and ends it on close or merge.

The user path this change must make work:

1. **API.** Turn review units on for a namespace, with a time to live and an `afterDestroy` value.
2. **Forge.** Open a review request. Read the review unit in the list of review units and in the summary comment.
3. **Forge.** Push to the review request. Read the new plan of the review unit.
4. **Forge.** Close or merge the review request. Read the destroy of the review unit in the unit read.
5. **Docs page.** Follow the commands of the page for review units.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Turn on review units with no `afterDestroy` fails with 422 after-destroy required. | The server names the field and its two values `keep` and `delete`. Send the setting again with one of them. | `PUT /api/dustpan/v1/namespaces/{namespace}/settings/review-units` |
| Turn on review units with a time to live past the namespace maximum fails with 422 time-to-live past maximum. | The server names the maximum. Send a smaller value, or raise `ephemeralTimeToLive` first. | `GET /api/dustpan/v1/namespaces/{namespace}/settings/unit-defaults` |
| Turn on review units fails with 409 `runner.pool-required`. | The namespace has no runner pool for jobs, so no review unit can be destroyed. Make a pool, then turn the setting on again. | `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools` |
| A review request gets no review unit. | The list of review units shows the reason: `fork-head`, `forge-unavailable`, `limit` or `name-taken`. | `GET /api/dustpan/v1/namespaces/{namespace}/review-units` |
| The plan of a review unit fails with `job.ErrSecretsWithheld`. | The plan opened no profile entry for its ref. The text names the setting `reviewRequestPlans.profiles`. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |

## What Changes

- The NEW namespace setting `reviewUnits` has three fields: `enabled` (default `false`), `timeToLive` and `afterDestroy`. Both last fields are required when `enabled` is `true`. They have no default. The route is `GET/PUT /api/dustpan/v1/namespaces/{namespace}/settings/review-units` (NEW).
- When a review request opens, the server starts one ephemeral unit of the origin `review-request` for each source unit that it matches. The unit is created at the head SHA from the code of the source unit.
- On each push, the server records the new head SHA and starts a plan of the review unit at that SHA.
- When the review request closes or merges, the server ends the review unit through the end call of `ephemeral-units`.
- `pkg/reviewunit` is a link record: the review request ID, the source unit ID, the ephemeral unit ID, the head SHA and the reason of a refusal.
- The fork rule `SameRepository`, the limit of 20 open review units and the name `<source name>-rr<number>` stay as before.
- The plan of a review unit uses the profile entries of its source unit under the owner decision on preview credentials (ADR 413). A write entry never reaches the plan.

Depends on:

- ephemeral-units
- start-plan-on-push-review
- report-plans-on-review-request

## Out of scope

- The ephemeral-unit model, the expiry, the warning, the destroy path, `afterDestroy` and the runner pool check: the change `ephemeral-units`
- The `access` field of a static secret, the flag "allowed for untrusted previews", preview approvals and the setting `reviewRequestPlans.profiles`: other changes. Until they land, the plan of a review unit opens no profile entry.
- An apply of a review unit. This change starts plans only (ADR 267 decision 9).
- A token claim `unit_origin`. The server does not add it.

## Usability

Where the path still costs the person time or surprises them:

- Until the setting `reviewRequestPlans.profiles` lands, a plan that needs a cloud credential fails. The error names the setting.
- A review unit plans each push but does not apply. The docs page says so.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The review request store is a port. (`pkg/reviewrequest/ports.go:28 (Store)`)
- The forge gives the closed state of a review. (`pkg/forge/forge.go:1237 (ReviewClosed)`)
- A trigger starts a plan through the job service only. (`pkg/trigger/dispatcher.go:68 (NewDispatcher)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 405: Profile credentials in review request plans, and review units in Milestone 5** (owner, 2026-12-05)

> 2. **Review units in Milestone 5 (owner, 2026-12-05).** Milestone 5 gives a temporary stack or workspace for each open review request. The server makes it for the review request and removes it when the review request closes.

- Changed by: ADR 409 changes decision 1; ADR 412 extends decision 2. Current rule: "this ADR, with ADR 409, 412".
- Effect: the start on open and the end on close or merge.
- Conflict: none.

**ADR 409: The ref of a plan, one namespace for each view, ownership rule entries, server-made grants, upgrade offers and drafts** (owner, 2026-12-05)

> - With `reviewRequestPlans.profiles` set to `none`, a plan of a ref that is not protected opens no profile. This holds for each source kind, not only `forge`.

- Changed by: ADR 410 extends decision 6 only. Current rule: "this ADR, with ADR 410".
- Effect: the plan of a review unit follows the setting. Under `none` it opens no profile entry.
- Conflict: none.

**ADR 407: Namespace roles, a token policy, ephemeral units, previews, promotions and upgrade offers** (owner, 2026-12-05)

> 3. **`afterDestroy` has no default (owner, 2026-12-05).** Q43-1. This differs from the recommendation of the PM. A unit that has a destroy time must have a value of `afterDestroy`: `keep` or `delete`. The server has no default for it. The server refuses a write that gives a unit a destroy time with no `afterDestroy`. The error names the missing field and the two values.

> - Ephemeral units are not available without a runner. The server refuses a destroy time on a unit with no runner that can destroy it.

- Changed by: ADR 409 extends decisions 3, 5 and 9 and changes decision 8; ADR 412 extends decision 3. Current rule: "this ADR, with ADR 409, 412".
- Effect: the setting `reviewUnits.afterDestroy` is required and has no default. Turning the setting on with no runner pool gives 409.
- Conflict: none.

**ADR 267: Run triggers: three kinds, a plan only, started through the job service**

> 9. **A trigger starts a plan and nothing else.**

- Changed by: ADR 407 changes decision 9, for the forks of a preview rule only. Current rule: "this ADR, with ADR 273, 299, 307, 310, 369, 370, 407".
- Effect: a push starts a plan of the review unit and nothing else. A review unit is not a fork of a preview rule.
- Conflict: none.

**ADR 411: Gate and approval rules live in a profile or in the repository** (owner, 2026-12-05)

> 4. **One source for each unit (owner, 2026-12-05).** The config of the unit names one source of its rules: a profile or the repository. The server never reads both for one unit, never merges them, and never chooses between them. The API shows the effective source of each unit.

- Changed by: none. Current rule: "this ADR".
- Effect: the review unit uses the rule source of its source unit, from the code at the head SHA.
- Conflict: none.

**ADR 412: A review unit is an ephemeral unit of a review request** (owner, 2026-12-05)

> 2. **One model, two origins (owner, 2026-12-05).** One ephemeral-unit model has two origins:
>    - A blueprint. A developer starts the unit through the API.
>    - A review request. The server starts the unit when the review request opens.

> 3. **The lifecycle of the origin "review request" (owner, 2026-12-05).**
>    - The server creates the unit at the head SHA, from the code of the source unit.
>    - The server updates the unit on each push.
>    - The server ends the unit when the review request closes or merges.
>    - The time to live is a safety net.
>    - `afterDestroy` is required.

> 4. **The source of the definition (owner, 2026-12-05).** The definition of a review unit comes from the code of the source unit at the head SHA. This closes QRU-3 of ADR 405.

- Changed by: none. Current rule: "this ADR".
- Effect: the whole change. Conflict: none.

**ADR 413: the owner decision on the credentials of previews and review units** (owner, 2026-12-05). Pull request 4784 writes this ADR. It is not on main yet, so this check gives its decisions in short form and quotes no line.

- A static secret in a profile carries `access: read` or `access: write`. A plan opens read. An apply opens write.
- The profile owner can flag a read entry "allowed for untrusted previews". The flag writes an audit entry.
- A flagged entry previews under the input-path rules of RFC 143. An unflagged entry previews an untrusted ref only after a preview approval. A write entry never reaches a plan.
- A review unit runs with the flagged read entries of its source unit. The proxy is recommended, never required.
- Decision 6 (a call of the lead): a static secret with no access goes to plans and to applies. The API shows its effective access as `read+write (default)`. A profile read warns when the profile holds both write entries and entries with no access.
- Effect: design decision 6. This closes QRU-2.
- Conflict: none.

RFC 143 ([previews of protected units from untrusted branches](../../../docs/rfc/0143-previews-of-protected-units-from-untrusted-branches.md)) gives the input paths and preview approvals. This change only names them.

Questions considered:

- Which credentials does a plan of a review unit get (QRU-2)? The owner decided it (ADR 413). See design decision 6.
- Does an entry with no access reach the plan of a review unit? No. Its effective access is `read+write (default)`, so it is not a read entry and cannot carry the flag (ADR 413 decision 6).
- Does a review unit come from a blueprint or from the code of the source unit (QRU-3)? From the code at the head SHA (ADR 412).
- Where do the time to live and `afterDestroy` come from? From the setting `reviewUnits`. Both are required, with no default, as ADR 407 decision 3 says.
- Does the token of a review unit job carry a claim `unit_origin`? No. The server does not add it. The origin is in the unit read.
- Does a review unit apply? Not in this change. A trigger starts a plan only (ADR 267 decision 9).

## Open questions

none
