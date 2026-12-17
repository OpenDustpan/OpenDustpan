SECURITY: this change is security code (ADR 250). A wrong "disjoint" loses state. Each layer has its own hostile test, and each guard has a mutation test. Review: a cheap-model review of the change, a Claude review for security, and the Opus review of the stack.

## 0. Confirm against the code first

- [x] 0.1 Read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 SECURITY. Write the adapter hostile table in the NEW file `internal/claimplan/reader_test.go`. Check: NEW test `TestReaderHostile` fails on main (the package does not exist).
- [ ] 1.2 SECURITY. Write the domain hostile table in the NEW file `pkg/workspace/claim_register_replace_test.go`. Check: NEW test `TestRegisterReplaceHostile` fails on main.
- [ ] 1.3 SECURITY. Write the handler hostile table in the NEW file `internal/api/runnerapi/claims_replace_test.go`. Check: NEW test `TestRegisterClaimReplaceHostile` fails on main.

## 2. Build

- [ ] 2.1 SECURITY. Add the NEW port `ClaimPlanReader` and its sentinels in the NEW file `pkg/workspace/claimplan.go`, and its conformance suite in the NEW file `pkg/workspace/workspacetest/claimplan.go`. In `pkg/workspace/workspacetest/claims.go`, change the existing replace case (it expects `ErrClaimReplace`) to the new rule. Check: `go test -race ./pkg/workspace/...` passes.
- [ ] 2.2 SECURITY. Add the NEW adapter in the NEW file `internal/claimplan/reader.go`. Check: `go test -race ./internal/claimplan/...` passes and runs the conformance suite.
- [ ] 2.3 SECURITY. In `pkg/workspace/claim_register.go`, call the checker for a claim with a replacement and a runner job, inside the write transaction, in place of the refusal with `ErrClaimReplace`. Check: `TestRegisterReplaceHostile` passes; removing each guard makes it fail (mutation list in the pull request).
- [ ] 2.4 SECURITY. In `internal/api/runnerapi/claims.go` and `internal/api/runnerapi/errors.go`, map a closure conflict to `claim-overlap` and each other result to `protocol.ErrorClaimClosureUnproven`. Check: `TestRegisterClaimReplaceHostile` passes.

## 3. Definition of done

- [ ] 3.1 E2e with real OpenTofu in the NEW file `e2e/claim_replace_test.go`, route POST /runner/v1/workspaces/{id}/claims with credential kind job token: job A replaces an instance with its closure, job B updates a disjoint resource, both claims are accepted; job C reads the replaced instance and is refused. Check: `make e2e` passes. Confirmed by: CI (the agent runs the fast checks only).
- [ ] 3.2 Docs, in `docs/guides/claims.md`: change the refusal row of a replacement and add the reason rows of the table in the proposal. Check: `make docs-lint` passes, and a test runs each command of the page.
- [ ] 3.3 Agent pre-run (human run-through in person-steps (claim-register-uses-closure-check 3.3)): Usability check: the developer finds the reason of a refusal from the page alone. Check: each refusal row names `GET /runner/v1/workspaces/{id}/claims`. Record the transcript in the pull request body.
- [ ] 3.4 Full check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).

## 4. Registration before the plan reader is available

- [x] 4.1 Reject duplicate or case-aliased replacement fields before a claim can be stored. TestRegisterClaimReplaceHostile checks the HTTP refusal, rejects a supplied graph and compares the live claims before and after each request.
- [ ] 4.2 Connect registration to trusted plan graphs for both jobs under the claim fence. The request addresses alone do not prove independence. Until 2.1 to 2.4 are complete, even apparently disjoint replacements still get 409 claim.closure-unproven.
