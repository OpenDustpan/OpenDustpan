---
version: 1
---

Roadmap: none. The owner added review units to Milestone 5 on 2026-12-05 (ADR 405 decision 2).

## Why

**Persona: developer.** A Developer opens a review request and wants a temporary stack or workspace for it. The Developer wants the server to make it, plan and apply it on each push, and remove it at close, with no manual cleanup.

A review unit is an ephemeral unit that a review request starts and ends (owner, 2026-12-05). The change `ephemeral-units` owns the model, the expiry, the destroy path and `afterDestroy`. This change is the trigger only. It starts a unit of the origin `review-request`, updates it on each push and ends it on close or merge.

The user path this change must make work:

1. **API.** Turn review units on for a namespace, with a time to live, an `afterDestroy` value and a sandbox profile. Read the effective mode: `apply` or `plan-only`, with the reason.
2. **Forge.** Open a review request. Read the review unit in the list of review units and in the summary comment.
3. **Forge.** Push to the review request. Read the new plan and the apply of the review unit. In plan-only mode, read the reason in the summary comment.
4. **Forge.** Close or merge the review request. Read the destroy of the review unit in the unit read.
5. **Docs page.** Follow the commands of the page for review units.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Turn on review units with no `afterDestroy` fails with 422 after-destroy required. | The server names the field and its two values `keep` and `delete`. Send the setting again with one of them. | `PUT /api/dustpan/v1/namespaces/{namespace}/settings/review-units` |
| Turn on review units with a time to live past the namespace maximum fails with 422 time-to-live past maximum. | The server names the maximum. Send a smaller value, or raise `ephemeralTimeToLive` first. | `GET /api/dustpan/v1/namespaces/{namespace}/settings/unit-defaults` |
| Turn on review units fails with 409 `runner.pool-required`. | The namespace has no runner pool for jobs, so no review unit can be destroyed. Make a pool, then turn the setting on again. | `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools` |
| A review request gets no review unit. | The list of review units shows the reason: `fork-head`, `forge-unavailable`, `limit` or `name-taken`. | `GET /api/dustpan/v1/namespaces/{namespace}/review-units` |
| Turn on review units with a sandbox profile that the server cannot find fails with 422 sandbox profile not found. | The server names the profile ID. The caller must also have `profile:read` on that profile. An ID that the caller cannot read gets the same answer. The ID of a deleted profile gets the same answer. | `GET /api/dustpan/v1/namespaces/{namespace}/profiles` |
| A review unit plans but does not apply. | The setting read and the summary comment show the mode `plan-only` and the reason `no-sandbox-profile`, `no-flagged-write-entry` or `sandbox-profile-deleted`. | `GET /api/dustpan/v1/namespaces/{namespace}/settings/review-units` |
| The apply of a review unit stops with the reason `review-units-disabled`, `mode-changed`, `sandbox-profile-changed`, `profile-changed`, `apply-entry-removed` or `profile-unavailable`. | The setting or the sandbox profile changed, or the sandbox profile was deleted, between the plan and the apply. With `profile-unavailable`, the server could not read the setting or the sandbox profile at the apply open. The next push plans again. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| The plan of a review unit fails with `job.ErrSecretsWithheld`. | The plan opened no profile entry for its ref. The text names the setting `reviewRequestPlans.profiles`. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |

## What Changes

- The NEW namespace setting `reviewUnits` has four fields: `enabled` (default `false`), `timeToLive`, `afterDestroy` and `sandboxProfile`. `timeToLive` and `afterDestroy` are required when `enabled` is `true`. They have no default. `sandboxProfile` is optional. It holds the stable ID of a profile, never its name (ADR 362). The route is `GET/PUT /api/dustpan/v1/namespaces/{namespace}/settings/review-units` (NEW).
- When a review request opens, the server starts one ephemeral unit of the origin `review-request` for each source unit that it matches. The unit is created at the head SHA from the code of the source unit.
- On each push, the server records the new head SHA and starts a plan of the review unit at that SHA. In the mode `apply`, an apply of that plan follows.
- The mode is `apply` only when `sandboxProfile` names a profile with at least one write entry with the flag "allowed for review-unit applies". Otherwise the mode is `plan-only`, with the reason `no-sandbox-profile`, `no-flagged-write-entry` or `sandbox-profile-deleted`. The setting read, the list of review units and the summary comment show the mode and the reason. There is no silent fallback. `sandbox-profile-deleted` is a reason of the mode at a push, the plan open included, and in the setting read only. The apply open never gives it.
- When the review request closes or merges, the server ends the review unit through the end call of `ephemeral-units`.
- `pkg/reviewunit` is a link record: the review request ID, the source unit ID, the ephemeral unit ID, the head SHA and the reason of a refusal.
- The fork rule `SameRepository`, the limit of 20 open review units and the name `<source name>-rr<number>` stay as before.
- The plan of a review unit opens only read entries with the flag "allowed for untrusted previews" (ADR 413 decision 2). A write entry never reaches the plan. The profile that the plan reads depends on the mode (lead, 2026-12-05):
  - In the mode `apply`, the plan reads the sandbox profile. So the plan matches the apply.
  - In plan-only mode, the plan reads the profile of the source unit (ADR 413 decision 5).
- The apply of a review unit uses only the flagged write entries of the sandbox profile. This follows ADR 413 decision 7. The preview approvals and the input-path rules of RFC 143 apply to the plan and to the apply.
- A preview approval binds to one head SHA. An approval of an older SHA does not start the apply of a new head (lead, 2026-12-05).

Depends on:

- ephemeral-units
- start-plan-on-push-review
- report-plans-on-review-request
- the change that builds the `access` field, the two flags and the stable entry ID (issue #4788). No change in `openspec/changes` builds it yet. Task 0.2 stops the work until it is on main.

## Out of scope

- The ephemeral-unit model, the expiry, the warning, the destroy path, `afterDestroy` and the runner pool check: the change `ephemeral-units`
- The `access` field of a static secret, the flag "allowed for untrusted previews", preview approvals and the setting `reviewRequestPlans.profiles`: other changes. Until they land, the plan of a review unit opens no profile entry.
- The build of the flag "allowed for review-unit applies" on a write entry. The build includes its storage, its write by the profile owner only, its audit entry and its read in the profile API. No change in `openspec/changes` builds it yet. The change that builds the `access` field and the flag "allowed for untrusted previews" must build it too. That change builds ADR 413 decisions 1 and 2, in the same entry rules. That change also gives each entry a stable entry ID that stays the same across revisions, renames and moves (lead, 2026-12-05). Until it lands, no entry carries the flag, so each review unit is `plan-only` with the reason `no-flagged-write-entry`. Issue #4788 tracks the build.
- A token claim `unit_origin`. The server does not add it.

## Usability

Where the path still costs the person time or surprises them:

- Until the setting `reviewRequestPlans.profiles` lands, a plan that needs a cloud credential fails. The error names the setting.
- Until the flag "allowed for review-unit applies" is built, each review unit is plan-only. The setting read and the summary comment give the reason. The docs page says so.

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

> 6. **A preview rule can apply to its own forks (owner, 2026-12-05).** Q55-1. This amends ADR 267 decision 9. The submit of a preview rule of RFC 55 can start an apply. It does so only on the forks that the rule made. Each gate and each approval rule of the fork applies, as for any change. No other automatic start applies.

- Changed by: ADR 409 extends decisions 3, 5 and 9 and changes decision 8; ADR 412 extends decision 3; "ADR 413 changes decision 6: an apply on each push of a review unit in the mode `apply` is the only added automatic start." Current rule: "this ADR, with ADR 409, 412, 413".
- Effect: the setting `reviewUnits.afterDestroy` is required and has no default. Turning the setting on with no runner pool gives 409. ADR 413 decision 7 cites decision 6 for the apply on each push. Each gate and each approval rule of the review unit applies to that apply.
- Conflict: none.

**ADR 267: Run triggers: three kinds, a plan only, started through the job service**

> 9. **A trigger starts a plan and nothing else.**

- Changed by: ADR 407 changes decision 9, for the forks of a preview rule only; "ADR 413 changes decision 9: an apply on each push of a review unit in the mode `apply` is the only added automatic start." Current rule: "this ADR, with ADR 273, 299, 307, 310, 369, 370, 407, 413".
- Effect: a run trigger still starts a plan only. The apply of a review unit is not a run trigger. It is the update on each push of ADR 412 decision 3, with the credential of ADR 413 decision 7. An apply on each push of a review unit in the mode `apply` is the only added automatic start (lead, 2026-12-05).
- Conflict: none. ADR 413 decision 7 records the change of ADR 407 decision 6 and ADR 267 decision 9, with the reverse "Changed by" items.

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

- Changed by: ADR 413 changes; ADR 413 extends; ADR 413 extends decision 3. Current rule: "this ADR, with ADR 413".
- Effect: the whole change. Conflict: none.

**ADR 413: A static secret has an access, and a flag allows untrusted previews** (owner, 2026-12-05)

> 5. **QRU-2 is closed (owner, 2026-12-05).** A review unit runs with the preview entries of its source unit: the read entries with the flag.

> 6. **A static secret with no access (lead, 2026-12-05).** A static secret with no access goes to plans and to applies.

- Changed by: none. Decision 7 (below) refines decision 5 for the mode `apply` (lead, 2026-12-05). Current rule: "this ADR".
- Effect: design decision 6. In plan-only mode, the plan of a review unit opens the flagged read entries of its source unit (decision 5). In the mode `apply`, it opens the flagged read entries of the sandbox profile. Decision 5 answered for plan-only review units, before a review unit had an apply credential. This closes QRU-2.
- Conflict: none.

**ADR 413 decision 7: The credential of a review unit apply** (owner, 2026-12-05)

> 7. **The credential of a review unit apply (owner, 2026-12-05).**
>    - The setting `reviewUnits` names a sandbox profile.
>    - A write entry of that profile can carry its own flag, "allowed for review-unit applies".
>    - The profile owner sets this flag. Setting the flag writes an audit entry.
>    - This flag is separate from the flag "allowed for untrusted previews".
>    - The server judges nothing about the key.
>    - A review unit applies on each push (ADR 407 decision 6, ADR 412 decision 3). The apply uses the flagged write entries.
>    - The plans of a review unit use the flagged read entries (decision 2).
>    - The source of these read entries depends on the mode (lead, 2026-12-05):
>      - In the mode `apply`, plans read the flagged read entries of the sandbox profile. So the plan matches the apply.
>      - In plan-only mode, plans read the flagged read entries of the source unit, as decision 5 says.
>      - This refines decision 5. Decision 5 answered for plan-only review units, before a review unit had an apply credential.
>    - An apply on each push of a review unit in the mode `apply` is the only automatic start that this decision adds (lead, 2026-12-05). It changes ADR 407 decision 6 and ADR 267 decision 9.
>    - The preview approvals and the input-path rules of RFC 143 apply to the plans and to the applies.
>    - When `reviewUnits` names no sandbox profile, review units are plan-only.
>    - When the profile has no flagged write entry, review units are plan-only.
>    - In plan-only mode, the API and the plan comment say so, with the reason. There is no silent fallback.
>    - ...
>    - **The revision of the sandbox profile (lead, 2026-12-05).**
>      - The plan stores the revision of the sandbox profile.
>      - At the apply open, the read at that time wins.
>      - A changed revision stops the apply with `profile-changed`.
>      - A removed entry or a removed flag stops the apply with `apply-entry-removed`.
>      - The two rules above overlap with the mode check. When the current revision has no flagged write entry, the mode check stops first. The reason is `mode-changed`, not `apply-entry-removed`.
>      - Each stop writes an audit entry. There is no fallback.
>    - **The check at the apply open (lead, 2026-12-05).**
>      - The plan record stores the pair of the profile ID and the revision number. The profile ID is the stable ID of the sandbox profile.
>      - At the apply open, one read checks all of these again:
>        - `enabled` is true.
>        - The effective mode is `apply`.
>        - `sandboxProfile` equals the stored ID.
>        - The revision equals the stored revision.
>      - On any difference, nothing opens. The apply stops with `review-units-disabled`, `mode-changed`, `sandbox-profile-changed` or `profile-changed`.
>      - The stop writes an audit entry and a line in the summary comment. The next push plans again.

- Changed by: none. The ADR's changelog records the lead's calls of 2026-12-05 in decision 7, and the overlap of `apply-entry-removed` with the mode check. Current rule: "this ADR".
- Effect: design decisions 2, 6 and 7. The setting `reviewUnits` gets `sandboxProfile`. The effective mode and its reason are in the API and the summary comment. This change refines the two lead calls quoted above: the order of the checks, the reason when no flagged write entry stays, and the match of entries by stable entry ID in one read snapshot (lead, 2026-12-05). The stored revision is the pair of the stable profile ID and the revision number (lead, 2026-12-05). The rule for a deleted sandbox profile refines the ID check of ADR 413 decision 7 (lead, 2026-12-06). The mode check holds for a deleted profile, so the ID check stops the apply (lead, 2026-12-06). A deleted sandbox profile is a third plan-only condition, next to the two quoted, with the reason `sandbox-profile-deleted` (lead, 2026-12-06).
- Conflict: none.

**Lead decisions (lead, 2026-12-05)**, partly recorded in ADR 413 decision 7 and all recorded in this change:

- In the mode `apply`, plans read the flagged read entries of the sandbox profile. In plan-only mode, they read those of the source unit. This refines ADR 413 decision 5.
- An apply on each push of a review unit in the mode `apply` is the only added automatic start. ADR 413 decision 7 changes ADR 407 decision 6 and ADR 267 decision 9.
- The read at the apply open wins. The apply opens only flagged write entries. The sandbox profile is in the same namespace, and the PUT needs `namespace:manage` and `profile:read`.
- The 403 for a flag write by a principal who is not the profile owner lives in the change that builds the flag. This change counts only stored flags.
- An approval of an older SHA does not start the apply of a new head.
- In the mode `apply`, an unflagged read entry of the sandbox profile opens in the plan only after a valid preview approval of the head SHA.
- The plan record stores the revision as the pair of the sandbox profile ID and the revision number. The apply open checks `enabled`, the mode and the pair again in one read. A difference stops the apply with a named reason.
- An ID that the caller cannot read gets the same 422 as an unknown ID.
- The checks at the apply open run in the order enabled, mode, sandbox profile ID, revision. The first difference names the one reason, with one audit entry. This refines the check at the apply open of ADR 413 decision 7 (superseded by the 2026-12-06 order with the read step).
- A removed entry or flag gives `apply-entry-removed`, unless the current revision has no flagged write entry. Then the reason is `mode-changed`. This refines the revision call of ADR 413 decision 7.
- The apply open matches entries across revisions by their stable entry ID, never by name or position (ADR 362). It exports the entries from the same read snapshot as the checks.

**Lead decisions (lead, 2026-12-06)**, recorded in this change. They replace the call of 2026-12-05 on a failed read at the apply open, which gave no reason:

- When the read of the setting or of the sandbox profile fails at the apply open, the apply opens nothing and stops with the new reason `profile-unavailable`, as `forge-unavailable` is for a failed forge read (lead, 2026-12-06).
- When the sandbox profile is deleted between the plan and the apply, so its deletion time is set or the stored pair no longer resolves, the apply opens nothing and stops with the reason `sandbox-profile-changed`, unless an earlier check stops the apply. This refines the ID check of ADR 413 decision 7 (lead, 2026-12-06).
- The checks at the apply open run in the order read, enabled, mode, sandbox profile ID, revision. The mode check holds when the profile that `sandboxProfile` names is deleted, or when the effective mode is `apply`. For a deleted profile, the ID check stops the apply. The ID check holds when `sandboxProfile` equals the stored ID, that profile is not deleted, and the stored pair resolves. A stored pair that does not resolve is a value of the read, not a read error (lead, 2026-12-06).
- The mode check holds for a deleted profile and computes no mode from it, so the ID check stops the apply (lead, 2026-12-06, confirmed).
- When `sandboxProfile` names a deleted profile at a push, the mode is `plan-only` with the new reason `sandbox-profile-deleted`. The setting read and the summary comment show it. A plan never reads a deleted profile (lead, 2026-12-06).
- `sandbox-profile-deleted` takes precedence over `no-flagged-write-entry`. It is a reason of the mode at a push, the plan open included, and in the setting read only. It never stops the apply open, and the apply open never maps it to `mode-changed` (lead, 2026-12-06).
- When the profile is deleted between the push and the plan open, the plan open gives `plan-only` with `sandbox-profile-deleted`, and no entry opens (lead, 2026-12-06).
- A setting PUT that names a deleted profile gets the same 422 sandbox profile not found as an unknown ID (lead, 2026-12-06).

**ADR 362: Owner decisions of 8 November 2026** (owner, 2026-11-08)

> Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it. A name is a label for people only.

- Changed by: ADR 363 extends decision 2 only. Current rule: "this ADR, with ADR 363".
- Effect: `reviewUnits.sandboxProfile` holds the stable profile ID. A rename of the profile keeps the link.
- Conflict: none.

RFC 143 ([previews of protected units from untrusted branches](../../../docs/rfc/0143-previews-of-protected-units-from-untrusted-branches.md)) gives the input paths and preview approvals. This change only names them.

Questions considered:

- Which credentials does a plan of a review unit get (QRU-2)? The owner decided it (ADR 413). In the mode `apply`, the plan reads the sandbox profile, so the plan matches the apply (lead, 2026-12-05). See design decision 6.
- Does an entry with no access reach the plan of a review unit? No. Its effective access is `read+write (default)`, so it is not a read entry and cannot carry the flag (ADR 413 decision 6).
- Does a review unit come from a blueprint or from the code of the source unit (QRU-3)? From the code at the head SHA (ADR 412).
- Where do the time to live and `afterDestroy` come from? From the setting `reviewUnits`. Both are required, with no default, as ADR 407 decision 3 says.
- Does the token of a review unit job carry a claim `unit_origin`? No. The server does not add it. The origin is in the unit read.
- Does a review unit apply? Yes, on each push, with the flagged write entries of the sandbox profile (ADR 413 decision 7). With no profile or no flagged write entry, it is plan-only, with the reason.
- Which read of the sandbox profile wins when the profile changes during a run? The read at the open of the apply wins. The server binds the plan to the profile revision. If the revision at the apply open differs, the apply opens nothing and stops (design decision 7).
- Does a preview approval of an older SHA start the apply of a new head? No (lead, 2026-12-05). The approval binds to its SHA (design decision 7).
- Who builds the flag "allowed for review-unit applies"? The change that builds the `access` field and the flag "allowed for untrusted previews" (Out of scope).

## Open questions

none
