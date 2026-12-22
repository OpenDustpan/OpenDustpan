## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [x] 1.1 Add failing conformance cases for per-unit and per-source caps on trigger.Store.Put in `internal/store/triggerstore/triggerstore_test.go:198`. Check: trigger conformance cap test fails on main: 21st trigger and 51st follower refused with the cap number
- [x] 1.2 Add failing cases for PUT count rules and lowered caps in `internal/store/triggerstore/triggerstore_test.go:198`. Check: trigger conformance PUT test fails on main: same source succeeds at cap, moved source recounts
- [x] 1.3 Add failing cases for cycle refusal with serialized writes in `internal/store/triggerstore/triggerstore_test.go:198`. Check: trigger conformance cycle test fails on main: closing save names the loop, concurrent closing saves serialize. Main already has them in `pkg/trigger/triggertest/store.go` (`caseCycleRefused`, `caseCycleAcrossTools`, `caseCycleDisabled`, `caseCycleReplace`, `caseCycleDelete`, `casePutConcurrentCycle`), and they pass on the memory reference, SQLite and PostgreSQL.
- [ ] 1.4 Add failing tests for the refusal of a stored cycle and of a stored chain deeper than 10 in the tests of the dispatcher (pkg/trigger/triggertest). The files of the dispatcher change with the follows start (#1211), so this task waits for it. Check: waits for an automatic follows start that runs. Main refuses each one with `trigger.run-as-denied` until jobs and output reads act as the run-as principal (the `job-service-unit-settings-pool` and `run-triggers` changes); then a dispatcher depth test with POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}/fire and a namespace administrator access token: depth 11 refused with audit entry and log line, a manual fire goes on

- [x] 1.5 TestApplyPutReadsChangedCaps covers a live increase and decrease. The shared store conformance cases in pkg/trigger/triggertest/caps.go cover the 21st trigger and 51st follower on both databases. The existing cycle and concurrent cases already pass on main.
- [x] 1.6 Resolve the cycle response mismatch before changing the status. The existing HTTP contract and golden tests require 409 for trigger.cycle. The plan calls for 422. Cap refusals use 422 and trigger.invalid. Resolved: the cycle refusal stays 409 with `trigger.cycle`, as main, the golden tests, `e2e/trigger_caps_test.go` and the run triggers guide have it. The proposal and the spec now say 409.

## 2. Side effects (computed from main)

- [x] 2.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change in the same pull request The flow `trigger save` in `internal/servertest/roundtrips_test.go` measures a save with the three checks of the limits. The other two files have no trigger flow.
- [x] 2.2 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 3. Definition of done

- [x] 3.1 Wire caps and the cycle check through the trigger routes. Check: PUT /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id} with a namespace administrator access token returns 422 with the cap number, or 409 with the loop path. Main does it: `TestTriggerCaps` in `e2e/trigger_caps_test.go`.
- [ ] 3.1.1 Wire the depth guard through the job dispatcher. Waits for an automatic follows start that runs (see 1.4).
- [x] 3.2 Prove serialization on each adapter. Check: conformance suite passes the concurrent closing-save case on SQLite and PostgreSQL
- [x] 3.3 Add an e2e step against the real server in NEW file `e2e/trigger_caps_test.go`. Check: make e2e: with a namespace administrator access token, POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers refuses the 21st trigger and PUT refuses a loop save; the depth 10 step is BLOCKED by write-state-version-unit-state-follows-trigger-start. Main has the step for the 21st trigger, the follower limit, live changes of both limits and the loop on PUT. The depth step moves to 3.7.
- [x] 3.4 Write the docs page for caps, cycle errors and the depth guard in NEW file `docs/guides/trigger-limits.md`. Check: make docs-lint passes on the page. Main has the page for the limits. The run triggers guide documents the loop refusal. The depth part moves to 3.7.
- [ ] 3.5 Run the full definition of done with a usability check from the docs page alone. Check: make check reports zero findings. Confirmed by: CI (the agent runs the fast checks only).

- [x] 3.6 Enforce both live installation limits at save in the namespace transaction. TestTriggerCaps exercises the 21st trigger, live changes, replacement above lowered limits and a loop on PUT. See docs/guides/trigger-limits.md.
- [ ] 3.7 Add the depth example to the guide and the depth step to `e2e/trigger_caps_test.go` when an automatic follows start runs. No depth guard ships with the save limits.

## 4. A check of the limits in each layer

- [x] 4.1 Add the port `trigger.LimitReader` and the shared rule `trigger.CheckLimits`. Both SQL adapters serve the port with the queries that the write transaction reads (`triggerstore.ReadUsage`). Check: the `limits:` cases of `pkg/trigger/triggertest` pass on the memory reference, SQLite and PostgreSQL.
- [x] 4.2 Check the limits in the manager before the write. A failed read refuses the save. Check: `TestManagerRefusesSaveAboveLimit` and `TestManagerLimitReadFailsClosed` fail when the check is removed.
- [x] 4.3 Check the limits in the HTTP adapter before it calls the manager, with the same answer and the same one audit entry. The adapter counts the followers of a source only for a caller that can read the source. Check: `TestHandlerRefusesSaveAboveLimit`, `TestHandlerLimitReadFailsClosed` and `TestHandlerCountsNoUnreadableSource` fail when the check is removed; `TestManagerLimitRefusalAuditedOnce` sees one entry.
- [x] 4.4 Keep the check of the store in the fenced write transaction. It decides when two saves run at the same time. Check: the store cases and `TestApplyPutFailsClosedOnLimitReadErrors` fail when the check is removed.
- [x] 4.5 Not applicable: the answers that a user sees do not change, so `docs/guides/trigger-limits.md` does not change.
