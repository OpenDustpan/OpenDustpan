SECURITY: this change is security code (ADR 250). A wrong "disjoint" loses state. Each layer has its own hostile test, and each guard has a mutation test. Review: a cheap-model review of the change, a Claude review for security, and the Opus review of the stack.

## 0. Confirm against the code first

- [x] 0.1 Read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 SECURITY. In `pkg/reviewrequest/reviewrequesttest/reviewrequesttest.go:191` (conflictCases), replace the pending case `AReplaceIsNeverDisjoint` with the NEW closure cases `AReplaceWithItsClosureInItsOwnPlanIsDisjoint`, `AReplaceWhoseClosureReachesTheOtherPlanConflicts`, `AReaderOutsideTheWriteSetConflicts`, `AnUnprovenClosureConflicts` and `TheCheckIsTheSameInBothDirections`. Check: NEW cases in `pkg/reviewrequest/reviewrequesttest`; `go test ./pkg/reviewrequest/...` lists them, and `TestCaseNamesAreUniqueAndNotEmpty` passes.
- [x] 1.2 SECURITY. Write the decoder hostile table. Check: NEW test `TestDecodeHostilePlans` in `internal/tofuplan` fails on main (the package does not exist).
- [x] 1.3 SECURITY. Write the domain hostile table. Check: NEW test `TestProveReplaceDisjointHostile` in `pkg/reviewrequest` fails on main.
- [x] 1.4 SECURITY. Write the adapter test that runs the conformance suite and the unknown kind. Check: NEW test `TestCheckerUnknownKindIsConflict` in `internal/conflictcheck` fails on main.

## 2. Build

- [x] 2.1 SECURITY. In the NEW file `pkg/reviewrequest/plangraph.go`, add the NEW `reviewrequest.PlanGraph` with unexported fields, the NEW `NewPlanGraph` and the NEW `ProveReplaceDisjoint`, and the field `Graph` of `PlanClosure` in `pkg/reviewrequest/ports.go:120`. Check: `go test -race ./pkg/reviewrequest/...` passes; removing each guard of `NewPlanGraph` makes `TestProveReplaceDisjointHostile` fail (mutation list in the pull request).
- [x] 2.2 SECURITY. Add the NEW file `internal/tofuplan/decode.go` with the NEW function `Decode`. Check: `go test -race ./internal/tofuplan/...` passes, and each hostile case gives an error or a not-provable graph.
- [x] 2.3 SECURITY. Add the NEW file `internal/conflictcheck/checker.go` with the NEW type `Checker`, and turn each conflict case of `reviewrequesttest` from pending into a real test. Check: `go test -race ./internal/conflictcheck/...` runs `RunConflicts` with no skipped case.

## 3. Definition of done

- [x] 3.1 The register route of the apply claim and its replace refusal stay as they are on main (`ErrClaimReplace`). The wiring of this checker into that route is the change `claim-register-uses-closure-check`. These files refer to `ErrClaimReplace`, and this change does not edit them: (read only) `internal/api/runnerapi/errors.go`, (read only) `pkg/workspace/claim_register.go`, (read only) `pkg/workspace/claim_register_layers_test.go`, (read only) `pkg/workspace/claim_register_test.go` and (read only) `pkg/workspace/workspacetest/claims.go`. Check: `go test ./pkg/reviewrequest/... ./internal/conflictcheck/... ./internal/tofuplan/...` passes.
- [x] 3.2 Docs page, add the new file `docs/explanation/plan-conflicts.md`: the closure of a replacement, the reasons `closure-reaches-other-plan`, `closure-not-in-write-set` and `closure-unproven`, and why an unproven closure takes turns. Add a link to the page in the "Explanation:" list of `README.md`, next to the link of `docs/explanation/security-model.md`. Write the NEW test `TestPlanConflictsDocs` in the NEW file `e2e/plan_conflicts_docs_test.go`, like `e2e/freeze_docs_test.go`. No route: the test checks the page text and runs each command that the page names. Check: `make docs-lint` passes, and `go test -tags e2e ./e2e/ -run TestPlanConflictsDocs -count=1` passes.
- [x] 3.3 Agent pre-run (human run-through in person-steps (closure-test-for-replacements 3.3)): Usability check: the developer finds the meaning of each reason from the docs page alone. Check: each reason row of the page names `tofu show -json plan.tfplan`. Record the transcript in the pull request body.
- [ ] 3.4 Full check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
