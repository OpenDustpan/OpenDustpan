## 1. The gate check at the start (first commit group)

- [x] 1.1 Add the basis, `RevisionOf` and `GuardStateStart` in NEW file pkg/gate/basis.go, with tests in NEW file pkg/gate/basis_test.go: one case for each input that changes the digest, a deleted and new gate with the same ID and version, and an empty stored value. Check: `go test ./pkg/gate -run 'Basis|GuardStateStart' -count=1` passes, and each case fails when its input leaves the digest
- [x] 1.2 Add the columns `gate_basis`, `end_reason` and `created_by_principal_id` to the baseline of each dialect, and the fields and accessors to `stack.Plan` and `stack.Update`. Check: the conformance suite of the update store reads them back on both stores
- [x] 1.3 Compare the gate revision in `StartUpdate` of both stores. The removal test is a conformance case that saves a gate between the read and the start and expects `stack.ErrGatesChanged`. The denial entry of the refusal that follows is read by the test of task 1.5. Check: `go test ./internal/store/sqlite ./internal/store/postgres -run Updates -count=1` passes
- [x] 1.4 Add `EndUnstarted` in pkg/stack/updates.go. Check: `go test ./pkg/stack -run EndUnstarted -count=1` passes, and a running update gives `ErrWrongUpdateState`
- [x] 1.5 Check the gates and the access limits in the start handler in internal/api/pulumi/stategate.go. The removal test and the test of the denial entry are in NEW file internal/servertest/pulumi_update_start_gate_test.go (the creator, an access limit, and the creator without a stable ID), internal/api/pulumi/stategate_start_test.go (a gate that changes in each attempt, the stable creator ID and a recycled subject) and pkg/dustpan/pulumi_update_gate_test.go (a job token). The case of another person is in pkg/gate/basis_test.go, and the case that another person ends no update is in internal/api/pulumi/stategate_start_test.go. The end and its audit entry commit in one transaction; the removal test is a conformance case that sends hostile entries. Check: `go test ./internal/servertest -run TestPulumiUpdateStartMeetsTheGate -count=1` passes
- [x] 1.6 Add an e2e step in e2e/pulumi_state_write_gate_test.go with the real Pulumi CLI: a proxy holds the start request, the test saves a deny gate, and the proxy lets the request go. The CLI shows the message of the gate, and the next `pulumi up` works after the gate is removed. Check: `make e2e` passes the step
- [x] 1.7 Update docs/guides/state-write-gates.md. Check: `make docs-lint` passes

## 2. The lifetime (a commit of its own)

- [x] 2.1 Refuse an update that is 24 hours old or older in `Updates.RefuseExpired`, with the code `update.expired`. The answer shows the expiry time, the reason and how to recreate the update. The start handler ends it for an authorized human attempt, not for a job token or another machine credential. The removal test and the test of the denial entry are in internal/api/pulumi/stategate_start_test.go. Check: `go test ./pkg/stack ./internal/api/pulumi -run Lifetime -count=1` passes
- [x] 2.2 Say the lifetime in docs/guides/state-write-gates.md. Check: `make docs-lint` passes

## 3. Definition of done

- [x] 3.1 Add ADR 486 that extends ADR 224 decision 16, as the project owner approved on 31 December 2026. Check: `make adr-index` and `make docs-lint` pass
- [x] 3.2 Regenerate the API description and the clients. Check: `make clients-check` passes
- [ ] 3.3 Run the usability check: a developer follows the guide alone. Check: the transcript is in the pull request body
- [ ] 3.4 Run the full check. Check: `make check` reports zero findings. Confirmed by: CI
