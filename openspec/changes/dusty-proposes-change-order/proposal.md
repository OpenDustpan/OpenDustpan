---
version: 4
---
Roadmap: `docs/roadmap.md:772` (Dusty proposes a change order).

## Re-scope (ADR 402, 2026-12-05)

ADR 402 accepted RFC 139. Dusty has no delegation now. The mode `propose` becomes the action family `propose` (RFC 139 item 23). A draft write is a step of a Dusty run in a Dusty session. It passes the check order of RFC 139 item 8 and carries the approval ID of ADR 402 decision 5. The error code `delegation.ended` of the earlier draft is withdrawn.

## Why

**Persona: developer.** A developer asks Dusty to draft infrastructure work. The developer needs a draft that names them, Dusty, the Dusty session and the approval, so that the review and the confirm stay with people.

The user path this change must make work:

1. **Console.** The person asks Dusty to propose a change for one unit, in a live Dusty session.
2. **API.** Dusty writes a draft, with the person, the agent, the session, the approval ID and a key from the run, the turn and the call index. If no approval, rule or autonomy level allows the draft write, the person first answers the approval request (RFC 139 item 10).
3. **API.** The person lists the change orders of the namespace and reads the draft. The answer shows the state `draft`.
4. **Console.** The person confirms the draft in `person-confirms`. Until then no review rule, approval, apply or gate treats it as a change order (ADR 344 decision 2, as ADR 406 amends it).

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The session ended before the draft, and nobody can answer | 403 with the reason `approval-unavailable` (RFC 139 item 9). Nothing is stored. | `GET /api/audit/entries` |
| A deny rule, the ceiling or the grants of the person refuse the draft for the unit | 403 with the existing error code `access.denied` (ADR 406, D2-6). Nothing is stored. | `GET /api/audit/entries` |
| The server cannot write the audit entry of the draft or of its denial | 503 with the NEW error code `audit.entry-write-unavailable` (ADR 406, D2-6). The server fails closed and stores nothing. | `GET /api/audit/check` |

Evidence for the claims above:

- No change order package exists on main. Proof: `ls pkg/changeorder` fails, and `rg -n 'changeorder' -g '*.go' pkg internal` finds no package of that name. The earlier draft of this change named an existing draft store, `changeorder.Service` and `CheckAgent`. None exists on main.
- No draft state exists in the code. Proof: ADR 344 line 27: "This ADR does not decide the state of a draft, the tool in ADR 122, the action name or the audit entry. A later ADR decides them." ADR 406 (owner, 2026-12-05) is that later ADR.
- No error code names a failed audit write. Proof: `docs/reference/tool-neutral-error-codes.md`, section "Audit API", lists `audit.entry-read-unavailable` (a read) and `audit.export-not-recorded` (an export) only.
- A grant on a principal takes act-as actions only. Proof: `pkg/access/delegation_pin_test.go:58 (TestGrantOnAPrincipalTakesDelegationActionsOnly)`.

## What Changes

- Dusty writes a draft of a change order for a unit, as a step of the action family `propose` (RFC 139 item 23). The draft is a change order in the state `draft`, not a separate record (ADR 406, D2-1, which amends ADR 344 decision 2). It names the person, the agent, the Dusty session and the approval ID, and carries the key of ADR 120 decision 11.
- The draft write needs one action, `changeorder:draft` (NEW; ADR 406, D2-2). The server still checks the reach of the person on each unit of the draft.
- The server runs the check order of RFC 139 item 8 at the draft write, with the grants of the person and the ceiling of Dusty (RFC 139 item 18). An ended session or approval allows nothing.
- No reader treats a `draft` change order as a change order until the confirm: no review rule, approval, verdict, signature, plan job, apply job, job request, gate, merge queue, schedule, limit of open change orders or dependency order. Each by-ID path that is not a draft route refuses a draft with 403 `access.denied` and one denial entry. The port adapter, the service and the HTTP handler each refuse it. The person confirms it in `person-confirms` (ADR 344 decision 2, as ADR 406 amends it).
- The list and read routes of change orders show the state, so a reader sees `draft`.
- A draft stays after the Dusty session or the approval ends, and the person may confirm it (ADR 406, D2-3).
- A refusal answers 403 `access.denied`. A failed audit write answers 503 with the NEW code `audit.entry-write-unavailable` and stores nothing (ADR 406, D2-6).
- The draft write goes through the audit entry of `every-step-audited`.

Out of scope:

- The confirm of the draft, in `person-confirms`.
- The audit entry shape, in `every-step-audited`.
- The end of a session or an approval, in `revoke-stops-work`.
- The session, the approvals, the rules and the check order, in the re-written `person-delegates-dusty`.
- The run in a session, in `dusty-run-names-delegation`.
- The change order package and its routes, in the change order work. They are not on main.
- The tool of ADR 122 and the MCP endpoint.

Depends on:

- `person-delegates-dusty`, re-written after ADR 402. The re-written change does not exist yet.
- `every-step-audited` and `dusty-run-names-delegation`. `every-step-audited` is also the source of the error code `audit.entry-write-unavailable`. Neither of the two depends on this change.
- A change that makes the change order package (ADR 190, ADR 196). None is in `openspec/changes/` on 20 November 2026. It is a dependency to be written.
- `dusty-agent-principal-on-model-connect` (archived 2026-12-05, on main) makes Dusty.

## Usability

Where the path still costs the person time or surprises them:

- The person sees the agent, the session, the approval and the person on the draft, so that they know whose draft they confirm.
- The list and the read show the state `draft`, so that the person knows which step they do. A draft has no approve control and no apply control.
- A draft outlives the session that made it, so the person does not lose work when they end a session.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- A grant on a principal takes act-as actions only. (`pkg/access/delegation_pin_test.go:58 (TestGrantOnAPrincipalTakesDelegationActionsOnly)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. The owner tags, the "Changed by" chain and the "Current rule" come from `docs/adr/INDEX.md`.

**ADR 344: An agent drafts a change order, and a person confirms it** (owner-tagged).

- Decisions that apply: 1 and 2 (current). Changed by: -. Chain to the end: none. Current rule: this ADR. It changes ADR 190 decision 14.
- Quote, decision 2: "The draft is not a change order until a person confirms it."
- Quote: "This ADR does not decide the state of a draft, the tool in ADR 122, the action name or the audit entry. A later ADR decides them."
- Effect: ADR 406 (owner, 2026-12-05) decides the draft state, the action names and the audit entry.
- Conflict: decision 2 says that the draft "is not a change order". ADR 406 (D2-1) amends it: a draft is a change order in the state `draft`, and nothing treats it as a change order until the confirm. The owner made this amendment, so this change follows ADR 406.

**ADR 354: Agent principals, delegation and the kind agent** (owner-tagged) with **RFC 121** (accepted by ADR 354 decision 6).

- Decision 1 (extended by ADR 402): "The person who delegated may confirm (owner, 2026-11-07)."
- Changed by: ADR 402. Quote: "ADR 402 extends decision 1: the person who delegated is now the person of the Dusty session or of the standing approval."
- RFC 121 decision 24: a change order that an agent drafts waits for the ADR 344 confirmation. Decision 26: the person is the proposer, and four-eyes sees the person. ADR 402 does not list decisions 24 and 26 among the replaced decisions.
- Effect: the proposer is the person of the Dusty session. The agent, the session and the approval are named on the draft.
- Conflict: none.

**ADR 402: Dusty acts on short approvals, not on long delegations** (owner-tagged: "Records the decision of the project owner of 5 December 2026 on RFC 139").

- Decisions that apply: 5 and 7 (current). Changed by: -. Chain to the end: none. Current rule: this ADR.
- Quote, decision 5: "The seventh field is `approvalID`. It holds the stable ID of the object that allowed the step (ADR 362)."
- Quote, decision 7: "Items 1 to 24 of the "Proposal" of RFC 139 apply."
- Effect: RFC 139 item 23 makes `propose` an action family and keeps ADR 344. RFC 139 items 3 and 8 give the credential and the check of a draft write (open question 5 is answered).
- Conflict: none.

**ADR 406: Dusty ends, change-order drafts and agent audit** (owner, 2026-12-05). Another pull request writes this ADR now. It is not on main yet, so this check gives the decisions in short form and quotes no line.

- Decisions that apply: D2-1, D2-2, D2-3 and D2-6.
- D2-1: a draft is a change order in the state `draft`, not a separate record. This amends ADR 344 decision 2. No review rule, approval, apply or gate treats a `draft` change order as a change order until the confirm. The list and read routes show the state.
- D2-2: one action for the draft write, and `changeorder:confirm` on the namespace. The server still checks the reach of the person on each unit.
- D2-3: the draft stays after the session or the approval ends, and the person may confirm it.
- D2-6: a refused draft gets 403 `access.denied`. A failed audit write gets a NEW 503 code and fails closed.
- Effect: open questions 1 to 4 of the earlier draft are answered. The draft action name `changeorder:draft` is the name that this change proposes for the "one action" of D2-2. If ADR 406 gives another name, this change follows ADR 406.
- Conflict: none. D2-1 amends ADR 344 decision 2 with the owner's word.

**ADR 190: Change orders: an object above jobs** (decisions 4 and 14 are owner-tagged).

- Decision that applies: 14 (changed by ADR 344). Changed by: ADR 222, 225, 299, 300, 344, 365. Chain to the end: ADR 222, 225, 299, 300, 344, 365, 286, 335, 351, 354, 328, 359, 377. Current rule: this ADR, with ADR 222, 225, 299, 300, 344, 365.
- Effect: an agent may draft and a person confirms.
- Conflict: none.

**ADR 120: Dusty, the built-in agent, runs on durable operations** (not owner-tagged). Decision 11 is current. Current rule: this ADR, with ADR 128, 129, 210, 297, 311, 314, 354, 367.

- Quote, decision 11: "Effects happen once. A step that proposes or cancels a change passes a key that it makes from the run, the turn and the index of the call."
- Effect: the draft write carries that key.
- Conflict: none.

**ADR 299: one integration with the Git host** (owner-tagged). Current rule: this ADR, with ADR 328, 359, 368.

- Quote, decision 35: "Agents never approve, on either side (owner)."
- Effect: a draft records no approval.
- Conflict: none.

## Open questions

Open questions: none

Questions considered and answered:

- Where does a draft live, and what is its state? A change order in the state `draft`. Nothing treats it as a change order until the confirm, and the list and read routes show the state. ADR 406, D2-1, which amends ADR 344 decision 2.
- What are the action names? One action for the draft write (`changeorder:draft`, NEW), and `changeorder:confirm` on the namespace. The server still checks the reach of the person on each unit. ADR 406, D2-2.
- What happens to a draft when the session or the approval ends before the confirm? The draft stays, and the person may confirm it. ADR 406, D2-3.
- What is the error code when the check order or the grants refuse the draft? 403 `access.denied`. A failed audit write gets the NEW 503 code `audit.entry-write-unavailable`. ADR 406, D2-6.
- May Dusty approve? No. ADR 299 decision 35.
- Who is the proposer? The person of the Dusty session (RFC 121 decision 26, ADR 402).
- What credential does Dusty use to write the draft? None of its own. The run holds the session ID, and the server runs the check order of RFC 139 item 8 at each call (ADR 402 decision 7, RFC 139 items 3 and 8).
- Does the scope of an hours approval block this change? No. The owner answered it on 2026-12-05: the same action on the same object, by stable ID (ADR 402 decision 3).
- What was the earlier route and action for the confirm of the draft? They are withdrawn. No line names them.
