## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" at its file, line and function on the current main, and confirm that the change order core and run-all-on-runner-discovery are on main. Record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add `TestNewFanOutCauseRefuses` (table: an empty change order ID, revision 0, an empty discovery job ID, an empty requester ID, a hidden character, a field longer than `MaxAgentFieldLen`) and `TestNewFanOutCauseSetsReason` in NEW file `pkg/audit/cause_test.go`. Check: both fail on main and pass after the change.
- [ ] 1.2 Add `TestCauseInHash` in `pkg/audit/cause_test.go`: an entry with a nil cause has the hash of main, and a change of one cause field changes the hash. Check: it fails on main and passes after the change.
- [ ] 1.3 Add `TestFanOutJobAuditCause` and `TestFanOutHistoryCause` in NEW file `internal/api/audit/cause_test.go`: a change order with a discovery job runs one plan job and one apply job. Check: `GET /api/audit/entries/{sequence}` and `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/context` show the cause with the change order, the revision, the discovery job, the requester and the reason `terragrunt run-all fan-out`; both fail on main.

## 2. Build

- [ ] 2.1 Add `Cause`, `NewFanOutCause`, `ReasonRunAllFanOut`, `ErrInvalidCause`, the getters and the field `Entry.Cause` in NEW file `pkg/audit/cause.go`, and the cause block in `ComputeHash`. Check: tests 1.1 and 1.2 pass, and `go test ./pkg/audit/...` passes.
- [ ] 2.2 SECURITY. Add the six cause columns and the all-or-none check constraint to the audit entries table in the schema of both dialects, and the queries (`make generate`). Check: removal test `TestCauseColumnsAllOrNone` inserts a partial row straight into each dialect and gets a constraint error; denial-entry test: not a request, the test checks that no row exists after the insert. `sqlc diff` is clean.
- [ ] 2.3 SECURITY. In the job store, read the change order row by the origin of the job in the transaction of the audit entry, and set the cause with `NewFanOutCause` when the row has a discovery job, in both SQL adapters. Check: removal test `TestStoreCauseFromOriginOnly` gives a job spec whose caller-side values name another discovery job and gets the cause of the real change order row; denial-entry test `TestStoreCauseRefusalAudited` makes `NewFanOutCause` fail and reads the refusal entry with the outcome `failure`.
- [ ] 2.4 SECURITY. Keep the strict decode of the job start request, with no `cause` field, and add a defense-in-depth comment where the handler builds the spec. Check: removal test `TestStartRefusesClientCause` sends a forged `cause` straight to the handler and gets 400 `request.body-invalid` and no job; denial-entry test `TestStartRefusesClientCauseAudited` reads the audit entry with the outcome `failure` and no cause.
- [ ] 2.5 Add `HistoryCause` and the field `HistoryItem.Cause` in `pkg/objectcontext/reader.go`, and the join of the job, its origin and its change order in the history reader. Check: `TestFanOutHistoryCause` passes, and an item of a job with no origin has no `cause` key.
- [ ] 2.6 Show `cause` in the entry of the audit API. Check: `TestFanOutJobAuditCause` passes, and an entry without a cause has no `cause` key.
- [ ] 2.7 Add `TestCauseKeepsStableIDs`: rename the workspace and remove the requester after the apply. Check: the audit entry keeps the same IDs and the subject of the write time, and the history item keeps the same IDs.
- [ ] 2.8 Add `TestNoCauseOutsideFanOut`: a job with no origin, a job of a change order with no discovery job, and the discovery job itself. Check: none of their audit entries or history items has a cause.

## 3. Definition of done

- [ ] 3.1 Extend the e2e step in `e2e/run_all_on_runner_discovery_test.go`: after the apply of 3 units, read the unit context of each unit and the audit entry of each apply job. Check: each shows the cause with the discovery job, the requester and the reason `terragrunt run-all fan-out`.
- [ ] 3.2 Add the section "Why a job ran" to `docs/guides/terragrunt-run-all.md`: the two reads, the exact reason value, and each error with the one command that helps. Check: a Go e2e test runs each command of the section against the e2e test server, and `make docs-lint` passes.
- [ ] 3.3 Agent pre-run (human run-through in person-steps (record-names-cause 3.3)): the developer finds the discovery job and the requester of one apply from the docs page alone. Check: the transcript is in the pull request body.
- [ ] 3.4 Run the full check suite. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only)
