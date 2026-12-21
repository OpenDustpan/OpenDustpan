---
version: 3
---
Roadmap: `docs/roadmap.md:775` (A person confirms it).

## Re-scope (ADR 402, 2026-12-05)

ADR 402 accepted RFC 139. Dusty has no delegation now. The person who delegated is now the person of the Dusty session (ADR 402, extension of ADR 354 decision 1). A change order that Dusty drafts still waits for the confirmation of ADR 344 (RFC 139 item 23). The confirm is not an approval of RFC 139: no session approval, hours approval or rule confirms a draft, and an agent never confirms. This change keeps its scope. ADR 406 (owner, 2026-12-05) answers its four open questions.

## Why

**Persona: developer.** A developer asks Dusty to draft a change and then confirms it before anything applies. Work moves only after a person says yes, and four-eyes still holds.

The user path this change must make work:

1. **Console.** Open the draft from Dusty and read the plan.
2. **API.** Confirm the draft with a console session. The draft moves from the state `draft` to a change order. Under a two-person rule, ask a second person to approve.
3. **API.** Read `GET /api/audit/entries` with a filter on the change order, and see the confirmation entry before any apply entry.
4. **Docs page.** Follow `docs/guides/approval-rules.md` to set `authorMayApprove` to false.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| An agent tries to confirm | 403 with the existing error code `access.denied`, and one denial entry. | `GET /api/audit/entries` |
| The person has no reach on one unit of the draft | 403 with `access.denied`, and one denial entry. The answer names the unit. | `GET /api/dustpan/v1/me/grants` |
| The server cannot write the audit entry of the confirm | 503 with the NEW error code `audit.entry-write-unavailable`. Nothing changes, and the draft stays in the state `draft`. | Try again later |
| The person of the Dusty session tries a second approval under a two-person rule | 403 with the existing error code `access.denied`. The answer names the approval rule and the setting `authorMayApprove`. | `GET /api/dustpan/v1/namespaces/{namespace}/approval-rules` |
| A confirm needs a fresh step and the caller has none | 403 with the existing error code `mfa.fresh-step-required`, only when `freshAuthEnabled` is on (ADR 385 decision 2). | The enrollment page |

Evidence for the claims above:

- Approval rules have e2e coverage on main. Proof: `e2e/approval_rules_test.go` and `e2e/state_write_gate_test.go`.
- The audit log has e2e and guide coverage on main. Proof: `e2e/audit_export_test.go` and `docs/guides/audit-log.md`.
- The error codes `access.denied` and `mfa.fresh-step-required` exist. Proof: `internal/errcode/errcode.go:19` and `internal/errcode/catalog_mfa.go:15`.
- On 2026-12-21 the change order package is on main (`pkg/changeorder/changeorder.go`), with no confirm route and no action `changeorder:confirm`. ADR 406 now names the action `changeorder:confirm` and the state `draft`. The confirm route comes with the change order package. The audit routes on main are `/api/audit/entries`, `/api/audit/entries/{sequence}`, `/api/audit/check` and `/api/audit/export` (`internal/api/audit/routes.go:49` to `:52`). `GET /api/audit/entries` has no filter on the object on main: it reads only `pageSize`, `pageToken` and `claimID` (`internal/api/audit/audit.go`, `parsePage`).

## What Changes

- Only a person confirms a draft of an agent. A request of an agent gets 403 `access.denied` and is written as a denial entry (ADR 344 decision 2, RFC 121 decision 24, ADR 406).
- The confirm moves a change order from the state `draft` to a change order. It needs the action `changeorder:confirm` on the namespace and the reach of the person on each unit of the change order (ADR 406, D2-1 and D2-2).
- The confirm and the approval are two steps. The confirm makes the change order. The approval is a separate act with its own audit entry (ADR 406, D2-4).
- The person may confirm a draft after the Dusty session or the approval ended (ADR 406, D2-3).
- `GET /api/audit/entries` gets a NEW query parameter `objectID` that filters the entries on one object (ADR 406, D2-5).
- A server whose store cannot list the entries of one object answers 501 with the NEW error code `audit.object-list-unavailable` to a request with `objectID`.
- When the server cannot write the audit entry of a confirm, it changes nothing and answers 503 with the NEW error code `audit.entry-write-unavailable` (ADR 406, D2-6).
- The person of the Dusty session may confirm (ADR 354 decision 1, as ADR 402 extends it).
- The person is the proposer, so four-eyes sees the person. Under `authorMayApprove` false the person of the Dusty session is not a different second approver (RFC 121 decision 26).
- The confirmation writes its audit entry before any apply entry of the change (RFC 121 decision 51).
- When `freshAuthEnabled` is on, the confirm needs a fresh step (ADR 385 decision 2 lists "a confirmation"). An access token never gives a fresh step (ADR 227 decision 6).

Out of scope:

- The Dusty session, the approvals and the rules, in the re-written `person-delegates-dusty`.
- The draft, in `dusty-proposes-change-order`.
- The audit entry shape, in `every-step-audited`.
- The rules that bind a confirmation to a plan revision, the race of a new revision and a confirm, the cancel of a queued destroy, and the re-check of the grant of a confirmer. The earlier draft of this change specified them. They belong to the change order package, which is not on main, and this change could not verify an ADR line for each of them. They go to the change that makes the package.
- The console screens.

Depends on:

- `person-delegates-dusty` (re-written after ADR 402; the re-written change does not exist yet), `dusty-proposes-change-order` and `every-step-audited`.
- The change order package. It is on main (`pkg/changeorder`, 2026-12-21). The route and the action of the confirm are not.

## Usability

Where the path still costs the person time or surprises them:

- The person may not see why a second approval is refused under `authorMayApprove` false. The refusal names the rule and the setting.
- The person of the Dusty session may expect one confirm to approve and apply. The console shows that a confirm and an approval are separate steps (ADR 406, D2-4).

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Main has a job gate status test for confirmation gates. (`pkg/job/gate_test.go:101 (TestConfirmationGateStatus)`)
- Main ships audit entries in order and moves cursors. (`pkg/audit/ship_test.go:258 (TestShipOnceCopiesEveryEntryInOrderAndMovesTheCursors)`)
- Main refuses a grant after a racing move. (`pkg/access/race_test.go:578 (TestGrantRefusedAfterARacingMove)`)
- Main leaves one entry and one operation for concurrent approvals. (`pkg/dustpan/auditchain_approval_test.go:112 (TestConcurrentApprovalsLeaveOneEntryAndOneOperation)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. The owner tags, the "Changed by" chain and the "Current rule" come from `docs/adr/INDEX.md`.

**ADR 344: An agent drafts a change order, and a person confirms it** (owner-tagged).

- Decisions that apply: 1 and 2. Changed by: -. Chain to the end: none. Current rule: this ADR.
- Quote, decision 2: "The draft is not a change order until a person confirms it."
- Quote: "This ADR does not decide the state of a draft, the tool in ADR 122, the action name or the audit entry. A later ADR decides them."
- Effect: ADR 406 decides the action name, the state and the audit entry of a confirm.
- Changed by: ADR 406 (owner, 2026-12-05) amends decision 2: the draft is a change order in the state `draft`, and nothing treats it as a change order until the confirm.
- Conflict: none. This change follows the amendment.

**ADR 354: Agent principals, delegation and the kind agent** (owner-tagged) and **RFC 121** (accepted by ADR 354 decision 6).

- Quote, ADR 354 decision 1: "The person who delegated may confirm (owner, 2026-11-07)."
- RFC 121 decision 24: a change order that an agent drafts waits for the ADR 344 confirmation. Decision 26: the person is the proposer, and four-eyes sees the person. Decision 27: "The agent never holds step-up. An agent never has a fresh authentication."
- Changed by: ADR 402. Quote: "ADR 402 extends decision 1: the person who delegated is now the person of the Dusty session or of the standing approval."
- Current rule: this ADR, with ADR 402. Conflict: none.

**ADR 402: Dusty acts on short approvals, not on long delegations** (owner-tagged: "Records the decision of the project owner of 5 December 2026 on RFC 139").

- Decisions that apply: 1 and 7 (current). Changed by: -. Chain to the end: none. Current rule: this ADR.
- Quote, decision 1: "A person answers an approval request with one of the scopes "allow once", "allow for the session" and "allow always"."
- Quote, decision 7: "Items 1 to 24 of the "Proposal" of RFC 139 apply."
- Effect: RFC 139 item 23 keeps ADR 344: a change order that Dusty drafts waits for the confirmation of the person. An approval of RFC 139 allows a step of Dusty. It is not the confirm of ADR 344.
- Conflict: none.

**ADR 190: Change orders: an object above jobs** (decisions 4 and 14 are owner-tagged).

- Decision that applies: 14 (changed by ADR 344). Current rule: this ADR, with ADR 222, 225, 299, 300, 344, 365. Chain to the end: ADR 222, 225, 299, 300, 344, 365, 286, 335, 351, 354, 328, 359, 377.
- Quote, decision 14: "An agent records no verdict: it submits its blocking threads in a review of the verdict `comment`."
- Effect: an agent records no verdict. Conflict: none.

**ADR 385: A fresh step is opt-in** (owner-tagged) and **ADR 227** (decisions 2 and 3 are owner-tagged).

- ADR 385 current rule: this ADR. ADR 227 current rule: this ADR, with ADR 301, 320, 339, 354, 373, 385.
- Quote, ADR 385 decision 2: "Off means no step (owner, 2026-11-15). When the setting is off, the server asks a person for no fresh authentication." The list that follows names "a confirmation".
- Quote, ADR 297 decision 18: "An access token never gives a fresh authentication (ADR 227 decision 6)."
- Quote, ADR 301 decision 4: "No factor, no fresh step (owner)."
- Effect: with the setting on, a confirm needs a fresh step, and a person with no factor cannot confirm. With the setting off, no step.
- Conflict: none.

**ADR 406: Dusty ends, change-order drafts and agent audit** (owner, 2026-12-05). This ADR was not on main when this check was written. It is on main now (2026-12-21). This check gives the decisions in short form and quotes no line.

- D2-1: a draft is a change order in the state `draft`, not a separate record. This amends ADR 344 decision 2. No review rule, approval, apply or gate treats a `draft` change order as a change order until the confirm. The list and read routes show the state.
- D2-2: one action for the draft write, and the action `changeorder:confirm` on the namespace for the confirm. The server still checks the reach of the person on each unit.
- D2-3: the draft stays after the Dusty session or the approval ends, and the person may confirm it.
- D2-4: two steps. The confirm makes the change order. The approval is a separate act with its own audit entry.
- D2-5: the proof of "no apply before confirm" is `GET /api/audit/entries` with a filter on the object.
- D2-6: an agent that confirms, and a person of the Dusty session who approves a second time under a two-person rule, get 403 `access.denied`. A failed audit write gets a NEW 503 code and fails closed.
- Owner decision, 2026-12-05: "A person who confirms a Dusty draft may also approve the change order. Confirm and approve are separate steps, each with its audit entry. Turn the skipped row into an explicit test." Effect: a confirmer who is not the author may approve; design 7a and task 1.2 test it.
- Effect: the four open questions of this change are answered. The NEW code is `audit.entry-write-unavailable` (503).
- Conflict: none. ADR 406 amends ADR 344 decision 2, and this change follows the amendment.

**ADR 299: one integration with the Git host** (owner-tagged). Quote, decision 35: "Agents never approve, on either side (owner)." Current rule: this ADR, with ADR 328, 359, 368.

## Open questions

Open questions: none

Questions considered and answered:

- What are the route, the action and the states of the confirm? The action `changeorder:confirm` on the namespace, with the reach of the person on each unit. The confirm moves the state `draft` to a change order (ADR 406, D2-1 and D2-2).
- Does a confirm count as an approval? No. They are two steps, each with its own audit entry (ADR 406, D2-4).
- Which audit read route proves "no apply before confirm"? `GET /api/audit/entries` with a filter on the object (ADR 406, D2-5).
- What is the answer to an agent that confirms? 403 `access.denied` (ADR 406, D2-6). A failed audit write gets the NEW 503 code `audit.entry-write-unavailable`.

- May the person of the Dusty session confirm? Yes (ADR 354 decision 1, as ADR 402 extends it).
- Does an "allow for the session", an "allow for N hours" or an "allow always" approval confirm a draft? No. RFC 139 item 23 keeps ADR 344, and the confirm is an act of the person. A different second person is needed only when the setting `authorMayApprove` is false.
- May the agent confirm or approve? No (ADR 299 decision 35, RFC 121 decision 27).
- Is a check of the jobs route enough for "no apply before confirm"? No. The audit log must show it too (roadmap step 3).
