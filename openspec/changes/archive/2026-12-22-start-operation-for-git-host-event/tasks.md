## 1. Store

- [x] 1.1 Add `EventReceipt.Start` to `pkg/forge/eventreceipt.go` and the cases to `pkg/forge/connectiontest/receipt_start_cases.go`. Check: the seven cases of the operation of a receipt do not compile on main, and pass on both stores after 1.2.
- [x] 1.2 Start the operation in the transaction of the receipt in `internal/store/sqlite/eventreceipt.go` and `internal/store/postgres/eventreceipt.go`. Check: `TestGitHostConformance` passes on SQLite and PostgreSQL.
- [x] 1.3 Guard: `CheckEventReceipt` in `internal/store/githoststore/githoststore.go` refuses a start request that is not valid. Removal test: the case "a receipt whose operation does not start stores nothing" fails without the guard. Denial entry: the route writes the entry of each refusal, see 2.2.

## 2. Service

- [x] 2.1 Add the planners and the start key in `pkg/forge/eventplan.go`, `pkg/forge/receive.go` and `pkg/forge/service.go`. Check: `TestReceiveEventStartsTheOperationOfItsPlanner`, `TestReceiveEventOfAKindWithNoPlannerStartsNothing` and `TestReceiveEventThatThePlannerSkipsStartsNothing` pass.
- [x] 2.2 Guard: a plan that fails refuses the delivery before the store. Removal test: `TestReceiveEventThatCannotBePlannedIsRefused`. Denial entry: `TestIntakeReasonsAreCountedAndAudited` in `internal/api/githubwebhook` reads the entry `git-host-event:receive` with the outcome denied for the reason `other`.
- [x] 2.3 Guard: `ParseEventHint` refuses input that is not one complete hint. Removal test: `TestParseEventHintRefusesHostileInput`. The guard reads a stored row and has no caller to deny, so it writes no entry here. The consumer records the failed operation.

## 3. Definition of done

- [x] 3.1 Write the SDK surface with `go run ./cmd/sdksurface -write`. Check: `make sdk-surface` passes.
