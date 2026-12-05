## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [ ] 1.1 Write failing conformance tests in the NEW file `pkg/gate/gatetest/ownership.go` and its test in the NEW file `pkg/gate/gatetest/ownership_test.go`: path match, two rules, evaluate mode, first match wins, no match gives `never` (only this row is BLOCKED by the owner answer to open question 1; pending owner answer), excuse scope, warn, apply recheck, count with fresh authentication and the record fields. Check: `go test ./pkg/gate/gatetest -run TestOwnership -count=1` fails on main.
- [ ] 1.2 SECURITY. Hostile table of the stored rule, in the NEW file `pkg/gate/ownership_stored_test.go`: an entry with no `result`, a `result` of `always`, 21 entries (only this row is BLOCKED by the owner answer to open question 2) and the string form of main. Each row gives `never` and a record with the cause. Check: `go test ./pkg/gate -run TestOwnershipStoredRuleFailsClosed -count=1`
- [ ] 1.3 SECURITY. Hostile table of the evaluation, in the NEW file `pkg/gate/ownership_eval_test.go`: entry 0 times out and entry 1 is a true `auto`; entry 0 reads an unknown fact; entry 0 has a Cedar error. Each row gives `never`, the record names `when[0]`, and entry 1 is not evaluated. Check: `go test ./pkg/gate -run TestOwnershipEvalStopsOnError -count=1`
- [ ] 1.4 SECURITY. Hostile table of the source kind, in the NEW file `pkg/gate/ownership_source_test.go`: an empty kind and the kind `pipeline` with `if` `context.source.kind != "forge"`; a forge kind with no stored event and `if` `!context.source.protected`; a trigger kind with no stored run trigger (only this row is BLOCKED by the owner answer to open question 3). Each row gives `never` with the cause. Check: `go test ./pkg/gate -run TestOwnershipSourceFailsClosed -count=1`

## 2. Build

- [ ] 2.1 SECURITY. Change `when` to the list of entries in `pkg/gate/rules.go:347` and the codec in `internal/store/gatestore/codec.go:45`. Add the whenEntry constructor that refuses an entry with no `result`. Implement the ownership matcher in the NEW file `pkg/gate/ownership.go`, with the evaluation in order and the stop on an error. Check: `go test ./pkg/gate/... ./internal/store/gatestore -count=1`
- [ ] 2.2 SECURITY. BLOCKED by the owner answer to open question 3 (pending owner answer). After the answer, add the source kind value `trigger` in `pkg/gate/facts.go` and the fixed table from the stored job source kind in the NEW file `pkg/gate/source_kind.go`. Check: `go test ./pkg/gate -run TestOwnershipSourceFailsClosed -count=1`
- [ ] 2.3 Add the record fields (rule, path set, entry index or failed entry and cause, result) next to autoApply in `pkg/gate/record.go:173`, and update `pkg/gate/testdata/record.json`. Check: `go test ./pkg/gate -count=1`
- [ ] 2.4 BLOCKED by the owner answer to open question 2 (pending owner answer). After the answer, test matching cost with 256 rules of 20 entries and the 4 KiB condition limit in the NEW file `pkg/gate/ownership_bench_test.go`. Check: `go test ./pkg/gate -run XXX -bench BenchmarkOwnership -count=1` shows at most 500 ms for 256 rules.

## 3. Side effects (computed from main)

- [x] 3.1 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [ ] 4.1 Add an e2e step: BLOCKED by the trigger fire route of #901 and the rule routes of rest-routes-ownership-rules-create. After they land, use POST /api/dustpan/v1/namespaces/{}/units/{}/triggers/{}/fire with a service access token and the real CLI. Check: e2e step shows autoApply true for the scheduled plan that matches an `auto` entry and a wait for a warn plan.
- [ ] 4.2 Write the docs page in the same pull request. It says that the first matching entry wins and that a scheduled apply still waits at the built-in gate of drift remediation. Check: The commands on the page run as written. Confirmed by: CI (an e2e step in the NEW file e2e/add_ownership_rules_conditional_auto_docs_test.go runs each command of the docs page against the e2e test server).
- [ ] 4.3 Agent pre-run (human run-through in person-steps (add-ownership-rules-conditional-auto 4.3)): Run the usability check. Check: The persona completes the path from the docs page alone. Record the transcript in the pull request body.
- [ ] 4.4 Run all checks. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
