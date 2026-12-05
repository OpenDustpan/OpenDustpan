## 0. Confirm against the code first

- [ ] 0.1 Confirm that each open question of the proposal has an answer, and update the design. Check: the proposal says "Open questions: none".
- [ ] 0.2 Read (read only) `pkg/reviewrequest/ports.go`, (read only) `pkg/forge/forge.go` and (read only) `pkg/trigger/dispatcher.go` on the current main, and record each difference from the design in the pull request body. Check: the pull request body lists the differences, or says that there are none.

## 1. failing tests

- [ ] 1.1 Write the conformance suite `pkg/reviewunit/reviewunittest` (NEW): make, list, remove, the fence, the audit entry in the same transaction, the limit of 20. Check: the suite fails on main.
- [ ] 1.2 Write a table test of `reviewunit.SameRepository` in `pkg/reviewunit/reviewunit_test.go` (NEW): same ID, other ID, empty IDs. Check: the test fails on main.
- [ ] 1.3 Write service tests in `internal/reviewunitsvc/service_test.go` (NEW): open, setting off, fork, forge read fails, limit, close, removal fails, push plans with no profile. Check: the tests fail on main.

## 2. Build

- [ ] 2.1 Add `pkg/reviewunit` with the model, the errors and the port. Check: `go test ./pkg/reviewunit/...` passes.
- [ ] 2.2 Add the table to the baseline of each dialect and the SQL adapters, and run the conformance suite against both. Check: `go test ./internal/store/...` passes for the new suite.
- [ ] 2.3 Add `internal/reviewunitsvc` and wire it to the forge events and the job service. Check: the tests of 1.3 pass.
- [ ] 2.4 Add the routes `GET /api/dustpan/v1/namespaces/{namespace}/review-units` and the namespace setting `reviewUnits.enabled`, with their actions and audit entries. Check: the route tests pass.

## 3. Side effects

- [ ] 3.1 Add the line of the review unit to the summary comment of the review request. Check: the report test shows the line.
- [ ] 3.2 Regenerate the API description and the clients. Check: `make clients-check` passes.

## 4. definition of done

- [ ] 4.1 Add an e2e step on the fake forge in `e2e/review_units_test.go` (NEW): open, push, close, and a fork that makes nothing. Check: the e2e step passes.
- [ ] 4.2 Write the NEW docs page `docs/guides/review-units.md`, run the usability check and run make check. Check: `make docs-lint` passes and make check reports zero findings in CI.
