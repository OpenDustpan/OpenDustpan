## 0. Confirm against the code

- [ ] 0.1 Confirm on main: `internal/agent/agent.go` (`Run`, `Actor`, `StopCredentialEnded`), `internal/agent/store.go` (`NewRun`, `RunStore`), `internal/agent/loop.go` (`KindTurn`, `Credentials`, `TurnKind`), `pkg/audit/audit.go` (`ApprovalID` after `every-step-audited`), `internal/agent/agenttest/runs.go`. Confirm that no SQL `RunStore`, no start route and no server wiring of `TurnKind` exist. Confirm that the re-written `person-delegates-dusty` is on main with the Dusty session and the check order.
- [ ] 0.2 BLOCKED by the open question of the proposal (the hours approval, RFC 142) for the check of a step under an hours approval. ADR 406 answers the other questions. Check: the answer is a repository record, and ADR 406 is on main.

## 1. Failing tests first

- [ ] 1.1 `internal/agent/agenttest/runs.go`: conformance cases for `RunStore.Create` with an empty, a stored and a read-back `SessionID`.
- [ ] 1.2 `internal/agent/loop_test.go`: a table for the resolve of the session at each step and before each tool call (live, ended between steps, ended before a tool call, unknown, other person).
- [ ] 1.3 `internal/agent/tools_test.go`: a table for the check order: an allow rule allows; a deny rule wins over an allow rule; `ask` with a live session records the request and waits; `ask` with no live session denies with `approval-unavailable`; an approval with no grant of the person fails; a destroy under a session approval asks again. Each writes the right entry with the session ID and the approval ID.
- [ ] 1.4 Handler tests in `internal/api/server`: start with no session, with an invalid session, with a console session (allowed), with a personal access token of the person (allowed), with a delegated token (403 `access.denied`, one denial entry), with a break-glass session (403 `access.denied`, one denial entry); read, list and cancel with a foreign run.
- [ ] 1.5 Each test in 1.1 to 1.4 fails when its guard is removed. Each refusal test also reads its denial entry.
- [ ] 1.6 `internal/agent/loop_test.go`: `TestRunEndsWithSessionEnded`. The run of an ended session stops with `session-ended`, and the end entry names the cause of the session end.

## 2. Build

- [ ] 2.1 `internal/agent/agent.go`, `store.go`: `SessionID` in `Run` and `NewRun`; the NEW stop reason `session-ended` (ADR 406, D1-1), added to the GLOSSARY entry "Stop reason".
- [ ] 2.2 `internal/agent/loop.go`: ports `Sessions` and `Approvals`; resolve at each step and before each tool call; set the audit block.
- [ ] 2.3 `internal/agent/toolset.go`: the check order next to the authorization check; the wait on `ask`.
- [ ] 2.4 SQL `RunStore` for `internal/store/sqlite` and `internal/store/postgres`, with the column `session_id` in `internal/store/schema/migrations/0168_baseline.sql`; both run the conformance suite.
- [ ] 2.5 Routes for start, read, list and cancel in a NEW package `internal/api/agent`; the start takes an idempotency key. The start accepts a console session or a personal access token of the person, and refuses a delegated token and a break-glass session (ADR 406, D1-2).
- [ ] 2.6 Wiring in `cmd/opendustpan`: register `agent.TurnKind` with the real `Credentials`, `Sessions` and `Approvals`.
- [ ] 2.7 NEW error codes `agent.session-required` and `agent.session-invalid` in the catalog file `internal/errcode/testdata/catalog/agent.txt` (NEW).
- [ ] 2.8 `internal/agent/loop.go`, `internal/agent/toolset.go`: at each tool call, set the NEW fields `ApprovalID` (the ID that `Approvals` returned) and `Reason` (the reason of the call) of `ToolCallRecord`, which `every-step-audited` task 2.1 adds. The `ToolAuditor` adapter of `every-step-audited` writes them. Check: a test in `internal/agent/tools_test.go` reads both in the record of an allowed call and of a denied call.

## 3. Side effects

- [ ] 3.1 Regenerate the API description, the clients and the golden files with their generators (`make generate`, `make clients-generate`). Never edit them by hand.
- [ ] 3.2 NEW page `docs/guides/dusty-runs.md`: the six steps of the user path, the errors and the one command that helps for each.
- [ ] 3.3 An e2e step that starts a run, answers one approval request, ends the session and sees the stop reason.
- [ ] 3.4 Usability check of the user path with the persona developer.
- [ ] 3.5 Extend `e2e/audit_export_test.go` on PostgreSQL through the real binary over TLS (moved from `every-step-audited` task 4.1): start a Dusty session, allow one step once, run the agent step, list `GET /api/audit/entries` and call `GET /api/audit/check`. Check: the NEW step function `checkAgentAudit`, next to `checkAuditExport`, passes in CI, and each agent entry holds the approval ID and the reason.

## 4. Definition of done

- [ ] 4.1 Each task above has its test and its evidence in the pull request body.
- [ ] 4.2 The Opus security review (rev2) is clean on the exact head.
- [ ] 4.3 `make check` passes with zero findings.
