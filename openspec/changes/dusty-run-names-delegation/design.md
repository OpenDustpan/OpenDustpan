## Context

Dusty acts for one person. A run records the person and the credential that started it, and the loop resolves both before each step and each tool call. ADR 402 accepted RFC 139: Dusty acts in a Dusty session (item 3), and each step needs an approval, a rule or the autonomy level of the person (items 6 to 8). This change puts the session into the run and into the resolve of each step. It puts the check order into each tool call, and the session and the approval ID into the audit entry. It also adds the parts a run needs to exist in a binary: the stored run, the routes and the wiring.

## Decisions

1. **The run names one Dusty session.** `agent.Run` and `agent.NewRun` get a `SessionID`. The start refuses an empty ID (`agent.session-required`, NEW proposed) and refuses a session that is unknown, ended or of another person (`agent.session-invalid`, NEW proposed). The ID never changes for a run.
2. **A start comes from the person** (ADR 406, D1-2). The start routes of a Dusty session and of a run accept a console session or a personal access token of the person. They refuse a delegated token and a break-glass session with 403 `access.denied`, and write one denial entry. The check reads the kind of the credential at the point of use, not a flag in the request.
3. **One resolve for the credential and the session.** The `Credentials` port keeps its job. A new small port `Sessions` resolves a session ID to its person and its end. The loop calls it at the start of each step and before each tool call, next to `Credentials.Resolve`. The run keeps no copy of the answer between steps. A session that ended stops the run with the NEW stop reason `session-ended`, and the end entry names the cause of the session end (ADR 406, D1-1).
4. **The check order allows a tool call.** A new small port `Approvals` runs the order of RFC 139 item 8 for the person, the action, the object and the argument digest. It returns `allow` with the ID of the object that allowed the step, `deny` with the cause, or `ask`. The `Toolset` runs a call only on `allow`, and only when the grants of the person and the ceiling grant of Dusty allow it too (RFC 139 item 18). On `ask` the turn records the approval request and waits. With no live session, `ask` becomes `deny` with `approval-unavailable` (RFC 139 item 9).
5. **A destroy is always "allow once".** A destroy or a replacement of a stateful resource matches no session approval, hours approval or rule (RFC 139 item 14). The `Approvals` port returns `ask` for it unless an unused "allow once" approval with the same argument digest exists.
6. **The audit block names the session and the approval.** The loop sets `agentSession` to the session ID and the seventh field to the approval ID that `Approvals` returned, with the credential kind `agent-run` (ADR 402 decision 5). The subject of the entry stays the person.
7. **Stored runs.** One SQL adapter for each dialect implements `agent.RunStore`, and runs the conformance suite in `internal/agent/agenttest`. The table gets the column `session_id`. The schema stays one file for each dialect (no tag has shipped).
8. **Routes.** The routes of the table of ADR 120 start, read, list and cancel a run. Each takes the same `agent:use` check as the tools. The start takes an idempotency key.
9. **Wiring.** The server registers `agent.TurnKind` in its durable runner next to the reap kind, with the real `Credentials`, `Sessions` and `Approvals`.
10. **The `Toolset` owns the audit of a step** (moved from `every-step-audited`, ADR 406 D2-6 and D3-1). Main has no production `Toolset`, and this change builds it, so the `Toolset` side of the audit is here. The reason step is first: `audit.ValidateReason` before the authorization check, the check order and any effect. A refusal records one denial with the fixed reason "reason not valid" and returns the NEW sentinel `agent.ErrInvalidReason` (400 `audit.reason-invalid`). Record before effect (decision 1 of `every-step-audited`): before the effect, the `Toolset` writes the entry of an allowed step through `RecordToolCall`. On any error, the step has no effect, and the call fails with `ErrAuditFailed` (503 `audit.entry-write-unavailable`). ADR 406 says "The call fails closed: the server does not do the step." After the effect, the `Toolset` writes an outcome entry through `RecordToolOutcome`, linked to the first entry by the `StepID` that `RecordToolCall` returned: `success` when the step is done, or `failure` with the cause (an error code, never the raw error text). If the outcome write fails, the `Toolset` writes one `slog` line at the error level with the step ID, and the call keeps the result of the effect, because the effect cannot be undone. The first entry of the step still exists, so no effect is ever without a record. When the effect is a write to the same store, one transaction for the effect and the entries is allowed, but not required. The conformance suite `agenttest.RunToolAuditor` of `every-step-audited` (task 2.0) runs on each `ToolAuditor`. The `Toolset` fake (`internal/agent/agenttest/toolset_fake_test.go`) does not run it: the fake is a `Toolset`, not a `ToolAuditor`, and it keeps its records in its own list (`toolset_fake_test.go:90` and `:119`). The production `Toolset` of this change uses the `pkg/dustpan` adapter, which runs the suite.

## Structure

`Sessions` and `Approvals` are ports in `internal/agent`, small, and implemented by the service of the re-written `person-delegates-dusty`. `Run.SessionID` is set only by `RunStore.Create`. A run read has no setter. The loop gets the resolved session and the check result as values in `TurnContext`, so a handler cannot keep them between steps.

## Contract

- `POST` start: body with `sessionId`, the prompt, the namespace and the optional limits. Answer: the run with `sessionId`, the person and the state.
- `GET` run and list: both return `sessionId`, the state (with "waiting for approval") and the stop reason. A list filter `sessionId` selects the runs of one session.
- Stop reason at the end of a session: `session-ended` (NEW). The end entry names the cause of the session end.
- Credentials that may start: a console session or a personal access token of the person. A delegated token or a break-glass session gets 403 `access.denied`.
- Error codes (NEW, proposed): `agent.session-required`, `agent.session-invalid`.

## Risks

- A session that ends during a model call lets that one model answer arrive. The run records it and ends before the tools step, so no tool runs.
- A run that waits for an approval holds a turn. The wait ends at the end of the session, and the 15-minute life of an "allow once" request (RFC 139 item 12) does not extend it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Port adapter | `RunStore.Create` refuses an empty session ID and stores the ID with the run in the same transaction | `agenttest` case: create with an empty ID fails; the stored row keeps the ID |
| Service | The start resolves the session: person, end | table: unknown, ended, other person |
| Loop | Each step and each tool call resolve the session again | an end between steps ends the run and no tool runs |
| Toolset | A call needs `allow` from the check order and the grants of the person and of Dusty | a call with no approval waits; a call with an approval and no grant of the person fails; a destroy under a session approval asks again |
| Toolset, reason (task 2.9) | `audit.ValidateReason` before any check or effect; the refusal writes one denial entry with "reason not valid" | rows CR, LF, U+2028, U+202E, 501 code points, not valid UTF-8: 400 `audit.reason-invalid`, no check or effect ran, one denial entry with no part of the value; removal test with the other two layers replaced by accepting fakes (task 1.11) |
| Toolset, audit write (task 2.10) | Record before effect: no effect unless `RecordToolCall` returns nil; the error is `ErrAuditFailed` | a `ToolAuditor` that fails for an allowed call, a denied call and a reveal: no effect, 503 `audit.entry-write-unavailable` (task 1.10) |
| Toolset, outcome write (task 2.10) | After the effect, one outcome entry linked to the first entry; a failed outcome write keeps the effect and the first entry and writes one log line with the step ID | a `ToolAuditor` whose `RecordToolOutcome` fails after a done effect and after a failed effect: the effect stays, the first entry stays, no outcome entry, exactly one log line that holds the step ID (task 1.10a) |
| HTTP handler | The start route accepts a console session and a personal access token of the person only. It refuses a delegated token and a break-glass session. | a delegated-token start and a break-glass start each get 403 `access.denied`, write no run and write one denial entry; a personal access token of another person gets `agent.session-invalid` |
