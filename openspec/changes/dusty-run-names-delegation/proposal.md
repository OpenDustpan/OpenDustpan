---
version: 7
---

Roadmap: `docs/roadmap.md:769` (A person delegates to Dusty).
Issue: No issue: a new change written from RFC 121 slices 3 and 6 and ADR 120 decision 8, as the plan refresh of 25 November 2026 asks, and re-scoped to RFC 139 by ADR 402. The pull request names the issue of the milestone when the lead assigns it.

## Re-scope (ADR 402, 2026-12-05)

ADR 402 accepted RFC 139. Dusty has no delegation now. A run names the Dusty session of RFC 139 item 3, not a delegation. Each tool call passes the check order of RFC 139 item 8, and its audit entry carries the approval ID of ADR 402 decision 5. The directory keeps its name `dusty-run-names-delegation` so that links stay valid. The error codes and the stop reason of the earlier draft are withdrawn. The codes below are NEW proposed codes.

## Why

**Persona: developer.** A developer asks Dusty a question in the console. Dusty acts for that developer in a Dusty session, so the run must say in which session it acts, and it must stop when that session ends. Today a run records the person and the credential only. A run that names no session cannot show "everything Dusty did for this person in this conversation".

The user path this change must make work:

1. **API.** In a console session, or with a personal access token of the person, start one Dusty run in a Dusty session. The start answer shows the run ID, the person, the session ID and the state.
2. **API.** Read the run. The answer shows the session ID, the credential kind `agent-run` and the stop reason when the run ended.
3. **API.** Dusty calls a tool that no approval, rule or autonomy level allows. The run waits for the approval request of RFC 139 item 10. The person answers it, and the call runs or is refused.
4. **API.** End the session while the run is active. The run ends at its next step or tool call.
5. **API.** List the audit entries of the run. Each tool call entry names the session ID and the approval ID next to the person.
6. **Docs page.** The developer reads how a run works in a Dusty session.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Start with no session ID | 422 with the NEW proposed error code `agent.session-required`. No run is written. | `GET` the list of own Dusty sessions (route of the re-written `person-delegates-dusty`) |
| Start with a session that is unknown, ended or of another person | 422 with the NEW proposed error code `agent.session-invalid`. The text names the cause. No run is written. | The same list route |
| Start with a delegated token or a break-glass session | 403 with the existing error code `access.denied`. No run is written, and one denial entry is written. | Start the run from the console, or with a personal access token |
| A tool call that nobody can approve (no live session) | The call is denied with the reason `approval-unavailable` (RFC 139 item 9). No tool runs. | `GET /api/audit/entries` |
| A tool call with a reason that `audit.ValidateReason` refuses | 400 with the existing error code `audit.reason-invalid`. The answer repeats nothing of the reason. No check and no effect runs. One denial entry with the fixed reason "reason not valid" is written. | Send the call again with a reason of at most 500 characters on one line |
| A tool call whose audit entry cannot be written | 503 with the NEW error code `audit.entry-write-unavailable` (from `every-step-audited`). The call has no effect. | `GET /api/audit/entries` after the database is back |
| A tool call that the never class, the ceiling or a deny rule refuses | The call fails with the existing agent denial. The entry names the never class, the policy rule or the deny rule (RFC 139 item 18). | `GET /api/audit/entries` |

Evidence for the claims above:

- A run holds no session reference of RFC 139. Proof: `internal/agent/agent.go:178` (`type Run struct`) has the fields `Subject` and `CredentialID`. `rg -n 'Delegation|DustySession' internal/agent -g '!*_test.go'` prints nothing.
- The start of a run takes no session. Proof: `internal/agent/store.go:18` (`type NewRun struct`) has no such field.
- The audit block has a seventh field that `every-step-audited` renames to `ApprovalID`, and no caller of the agent sets it. Proof: `pkg/audit/audit.go:243` (`DelegationID`); `rg -n 'DelegationID' internal/agent -g '!*_test.go'` prints nothing.
- The loop resolves the credential at each step and before each tool call, and ends the run with `credential-ended`. Proof: `internal/agent/loop.go:64` (`type Credentials interface`) and `internal/agent/agent.go:99` (`StopCredentialEnded`).
- The loop is a durable kind with four steps. Proof: `internal/agent/loop.go:18` (`KindTurn`) and `internal/agent/loop.go:124` (`func TurnKind`).
- Main has no SQL adapter of `agent.RunStore`, no route that starts a run and no code that registers `TurnKind` in the server. Proof: `rg -n 'agent\.RunStore|agent\.TurnKind|agent\.NewRun' -g '*.go' cmd internal pkg` prints only `internal/agent/` and `internal/agent/agenttest/`.
- Main has no production `Toolset`. Proof: `agent.Toolset` is an interface (`internal/agent/toolset.go:18`), its only implementation is the fake in `internal/agent/agenttest/toolset_fake_test.go`, and `rg -n 'RecordToolCall' -g '*.go' -g '!*_test.go' .` prints only `internal/agent/toolset.go:133` and `:135`. Tasks 2.3 and 2.8 of this change edit `internal/agent/toolset.go`, so the `Toolset` assertions that `every-step-audited` cannot test live here (tasks 1.7 to 1.11).
- No Dusty session, approval or agent approval rule exists on main. Proof: `rg -n 'approval-ended|approval-unavailable|DustySession' -g '*.go' .` prints nothing.

## What Changes

This change is the Dusty run job: a run in a Dusty session, with the check of RFC 139 item 8 at each tool call.

This change lands the production agent.Toolset.

- A run records the ID of its Dusty session. The start of a run takes it, and a start with no live session of the same person fails (RFC 139 item 3).
- A console session or a personal access token of the person can start a Dusty session and a run. A delegated token never can (ADR 406, D1-2).
- The loop resolves the credential and the session at the start of each step and before each tool call. A session that ended (RFC 139 item 5) stops the run. Its stop reason is the NEW reason `session-ended`, and the end entry names the cause of the session end (ADR 406, D1-1).
- Each tool call runs the order of RFC 139 item 8: the never class, the administrator ceiling, deny rules, ask rules, allow rules, the autonomy level, and then `ask`. The grants of the person and the ceiling grant of Dusty still apply (RFC 139 item 18).
- An `ask` sends the approval request of RFC 139 item 10 to the person, and the turn waits for the answer. When nobody can answer, the call is denied with `approval-unavailable` (RFC 139 item 9).
- A destroy or a replacement of a stateful resource is always "allow once" with the typed confirmation (RFC 139 item 14). No session approval, hours approval or rule covers it.
- The `Toolset` checks the reason of each tool call with `audit.ValidateReason` before any other check and before any effect (ADR 406, D3-1). A refusal answers 400 `audit.reason-invalid` with the NEW sentinel `agent.ErrInvalidReason`, and writes one denial entry with the fixed reason "reason not valid" and no part of the value.
- When the `ToolAuditor` returns an error, the `Toolset` runs no effect and fails the call with `ErrAuditFailed`, which the API maps to 503 `audit.entry-write-unavailable` (ADR 406, D2-6). Record before effect: before the effect, the `Toolset` writes the entry of an allowed step; on any error, the step has no effect. After the effect, it writes an outcome entry linked to the first entry by its step ID: done, or failed with the cause. If the outcome write fails, it writes one log line with the step ID, and the effect stays, because it cannot be undone. When the effect is a write to the same store, one transaction for both is allowed but not required.
- The audit entry of each tool call carries the session ID in `agentSession`, the approval ID in the seventh field and the credential kind `agent-run` (RFC 139 item 17, ADR 402 decision 5).
- The SQL adapter of `agent.RunStore` for each dialect, the routes to start, read, list and cancel a run, and the wiring of `TurnKind` in the server (ADR 120 decision 8 and the route table of ADR 120). These do not exist on main, and a run in a session needs them.
- A user docs page for a run in a Dusty session.

Out of scope:

- The Dusty session, the approval request, the approvals, the rules, the autonomy level and the ceiling as stored objects with their routes. They belong to the re-written `person-delegates-dusty`.
- Creating Dusty as an agent principal on model connect. It is on main (`dusty-agent-principal-on-model-connect`, archived 2026-12-05).
- The agent class of each catalog action and the `never` class (RFC 121 decision 20).
- The check of `change.planned`, `change.apply`, `state.write` and the job token for jobs, and the work that carries a session or a standing approval.
- The end of approvals and rules and the stop of work (`revoke-stops-work`).
- The reason text of each step in the audit entry (`every-step-audited`).
- The stream of an answer (ADR 314) and the console pages.

Depends on:

- `person-delegates-dusty`, re-written after ADR 402. The re-written change does not exist yet.
- `every-step-audited` (the field `ApprovalID`, the fields `ApprovalID`, `Reason` and `Cause` of `ToolCallRecord`, the `ToolAuditor` adapter, the `StepID` that `RecordToolCall` returns, the method `RecordToolOutcome`, the port `audit.MultiAppender` and the code `audit.entry-write-unavailable`, which `every-step-audited` owns and adds). Task 2.8 fills those fields at each tool call. Tasks 1.7 to 1.11 hold the `Toolset` assertions that moved from `every-step-audited` (its old tasks 1.1 to 1.2c), because main has no production `Toolset` and this change edits it. Task 3.5 holds the e2e step of an agent step that moved from `every-step-audited`. `every-step-audited` does not depend on this change.
- `dusty-agent-principal-on-model-connect` (archived 2026-12-05, on main).

Builds on (not a change):

- ADR 354 and ADR 402 (accepted, owner-tagged), RFC 139 items 3, 5, 8, 9, 10, 14, 17 and 18.

## Usability

Where the path still costs the person time or surprises them:

- A person who ends a session sees an active run end at its next step, not at once. The read of the run shows the stop reason and the time.
- A run that waits for an approval shows the state "waiting for approval" and the request, so the person does not read it as a hang.
- A start that fails names the one cause, so the person does not need to read the session to find it.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The run record holds the person and the credential ID. (`internal/agent/agent.go:178 (Run)`)
- The loop resolves the credential before each step and before each tool call. (`internal/agent/loop.go:64 (Credentials)`)
- A credential that ended stops the run with `credential-ended`. (`internal/agent/agent.go:99 (StopCredentialEnded)`)
- The audit block has a seventh field, `DelegationID` on main, that `every-step-audited` renames to `ApprovalID`. (`pkg/audit/audit.go:243 (DelegationID)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`.

**ADR 354: Agent principals, delegation and the kind agent** (owner-tagged, all decisions).

- Decisions that apply: 1 (extended by ADR 402), 2 (extended by ADR 402), 6 (changed by ADR 402).
- Changed by: ADR 402. Chain to the end: ADR 402.
- Current rule: this ADR, with ADR 402.
- Quote, header: "Changes ADR 120 decisions 13, 14, 15 and 16: Dusty becomes an agent principal, and a run names a delegation."
- Quote, Changed by: "ADR 402 extends decision 1: the person who delegated is now the person of the Dusty session or of the standing approval."
- Quote, Changed by: "ADR 402 changes decision 6: RFC 139 replaces or recasts RFC 121 decisions 9 to 16, 19, 23, 31 to 34 and 51."
- Effect: the header line "a run names a delegation" now reads, through ADR 402, as "a run names a Dusty session". RFC 121 decisions 9, 10 and 16 apply only as RFC 139 recasts them.
- Conflict: none.

**ADR 402: Dusty acts on short approvals, not on long delegations** (owner-tagged: "Records the decision of the project owner of 5 December 2026 on RFC 139").

- Decisions that apply: 5 and 7 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote, decision 5: "The seventh field is `approvalID`. It holds the stable ID of the object that allowed the step (ADR 362)."
- Quote, decision 7: "Items 1 to 24 of the "Proposal" of RFC 139 apply."
- Quote, Consequences: "The changes cannot be spec-ready until the PM records these two points."
- Effect: RFC 139 items 3, 5, 8, 9, 10, 14, 17 and 18 are the rules of this change. The open point of the hours scope (the open question, RFC 142) blocks the check of a step under an hours approval.
- Conflict: none.

**ADR 120: Dusty, the built-in agent, runs on durable operations** (owner decisions inside, not tagged as a whole).

- Decisions that apply: 8 (current), 9 (current), 13 (changed by ADR 297 and ADR 354), 14 (changed by ADR 297 and ADR 354), 15 (changed by ADR 354), 16 (changed by ADR 354).
- Changed by: ADR 128, 129, 210, 297, 311, 314, 354, 367. Chain to the end: ADR 129, ADR 210, ADR 297, ADR 311, ADR 314, ADR 354, ADR 367.
- Current rule: this ADR, with ADR 128, 129, 210, 297, 311, 314, 354, 367.
- Quote, decision 8: "Each turn is one durable operation of the kind `agent.turn` (ADR 72 decision 1)."
- Quote, decision 13: "It never stores the credential, and never keeps a principal from one step to the next."
- Quote, decision 14: "the run ends with the stop reason `credential-ended`."
- Quote, decision 15: "Dusty is not a principal."
- Effect: Decision 15 no longer holds (ADR 354). The change keeps the chain of turn operations and the resolve at each step. It adds the Dusty session to that resolve and a stop reason next to `credential-ended`. It never stores a credential.
- Conflict: none after ADR 354.

**ADR 406: Dusty: the ends of a session, change order drafts and the audit of agent steps** (owner-tagged (all decisions), 2026-12-05). On main: `docs/adr/0406-dusty-session-ends-change-order-drafts-and-the-audit-of-agent-steps.md`.

- Decisions that apply: 1 (D1-1), 2 (D1-2), 13 (D2-6), 14 (D3-1), all current.
- Changed by: ADR 409 extends decision 11, which this change does not use. Chain to the end: ADR 409.
- Current rule: this ADR, with ADR 409.
- Quote, decision 1 (D1-1): "A Dusty run gets the stop reason `session-ended` when its Dusty session ends." and "The audit entry of the stop names the cause."
- Quote, decision 2 (D1-2): "A console session of the person or a personal access token of the person starts a Dusty session. A delegated token never starts one."
- Quote, decision 13 (D2-6): "A denial entry that the server cannot write answers 503 with a new error code for a failed audit write. The call fails closed: the server does not do the step."
- Quote, decision 14 (D3-1): "The reason of an agent step comes from the call. `audit.ValidateReason` accepts or refuses it as it is, with no other allowlist."
- Effect: open questions 2 and 3 of the earlier draft are answered. The start route accepts a console session and a personal access token, and refuses a delegated token. The `Toolset` checks the reason first, and a failed audit write stops the step with 503.
- Record before effect: decision 10 of `design.md` follows ADR 406 decision 13 (D2-6), line 84: "A denial entry that the server cannot write answers 503 with a new error code for a failed audit write. The call fails closed: the server does not do the step." The entry of an allowed step is written before the effect, so a failed write stops the step. The outcome entry after the effect links to that first entry. A failed outcome write leaves the effect and the first entry, and writes one log line with the step ID.
- Conflict: none. RFC 139 item 3 names the console session that started a Dusty session. D1-2 adds the personal access token and does not remove the console session.

**ADR 297: Console sessions are sealed cookies, not stored sessions** (owner direction, 2026-10-31).

- Decisions that apply: the change of ADR 120 decisions 13 and 14 (current).
- Changed by: ADR 301, ADR 333. Chain to the end: ADR 301, ADR 333.
- Current rule: this ADR.
- Quote: "a run that a console session starts resolves the sign-in that it records, not a stored session."
- Effect: The Dusty session ID is a stored reference to a Dusty session, not to a console session. The run still resolves the sign-in. The change stores no credential.
- Conflict: none.

**ADR 314: Jobs are for user workloads, and Dusty streams its answers** (owner decisions of 2026-10-18).

- Decisions that apply: 1 (current), 2 (current).
- Changed by: ADR 357. Chain to the end: ADR 357.
- Current rule: this ADR, with ADR 357.
- Quote, decision 1: "They are never for platform logic of ours (backups, HTTP webhooks and similar)."
- Effect: A Dusty run is a durable operation, not a job. The change adds no job. The stream is out of scope.
- Conflict: none.

## Open questions

Open questions: 1, parked

1. **What does an "allow for N hours" approval match, and how does the server keep it?** ADR 402 "Consequences" keeps this open for the PM. The check of a tool call under an hours approval needs the match (the action, the object or the namespace) and the stored shape (an approval rule of RFC 139 item 7 or an approval object of its own). Decides: the PM, in RFC 142, then a repository record.

Questions considered and answered:

- What is the stop reason of a run when its Dusty session ends? The NEW reason `session-ended`, with the cause of the end in the entry (ADR 406, D1-1). `revoke-stops-work` uses the same reason.
- May a personal access token or a delegated token start a Dusty run? A console session or a personal access token of the person can. A delegated token never can (ADR 406, D1-2).
- Does a Dusty run name a delegation, or an approval? A Dusty session, which holds the approvals (owner, 2026-12-05, ADR 402).
- What allows a tool call? The order of RFC 139 item 8, with the grants of the person and the ceiling of Dusty (RFC 139 item 18).
- Where are the `Toolset` assertions of `every-step-audited`? Here, in tasks 1.7 to 1.11, because main has no production `Toolset` and tasks 2.3 and 2.8 edit it. The dependency goes one way: this change depends on `every-step-audited`.
- What does a call with an invalid reason get? 400 `audit.reason-invalid` before any check or effect, and one denial entry with the fixed reason "reason not valid" (ADR 406, D3-1).
- What does the audit entry of a call name? The session in `agentSession` and the approval ID in the seventh field (ADR 402 decision 5).
