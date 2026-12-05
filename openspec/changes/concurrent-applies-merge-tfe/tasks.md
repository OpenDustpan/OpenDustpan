## 0. Confirm against the code first

- [ ] 0.1 Confirm that the merge method of the workspace service and its three refusal sentinels (read, not changed) exist on main, from concurrent-applies-merge-core, and that the upload handler in internal/api/tfe/state_write.go:299 calls the upload method of the service. No route: the task reads the code only. Check: `grep -rn "func (s \*Service) MergeStateUpload" .` prints one line.

## 1. Failing tests first

- [ ] 1.1 SECURITY. Add a hostile adapter test in NEW file internal/api/tfe/claim_merge_adapter_test.go. The test creates a state version with the job token in the Authorization header, then sends each hostile case straight to `PUT /api/v2/state-uploads/{id}/{token}` with the capability only and no Authorization header: a mismatched fence, a foreign claim, a bad lineage, malformed JSON, a capability of a claim-bound version used after the claim ended, a capability replayed after finalize with changed content, an upload for version A with the capability of version B, a create with the job token of a foreign job's claim, and an upload whose header, query value or body names a claim of another job. A request header, query value or body that names a claim must not select the merge path. Check: NEW test `TestClaimMergeAdapter_HostileInput` fails on main and expects 409 (`claim.ended`, `state-version.base-superseded`, `state-version.instance-conflict`), 423 (`state-version.whole-unit-locked`), 403, 422 or 400 with no state change.
- [ ] 1.2 Add the NEW test `TestUploadRoutes_ScopeUnchanged` in internal/api/tfe/claim_merge_adapter_test.go. It shows that both upload routes keep the upload scope and that no action changes. Check: `go test ./internal/api/tfe/ -run TestUploadRoutes_ScopeUnchanged -count=1` passes.

## 2. Wiring

- [ ] 2.1 SECURITY. In the upload handler of internal/api/tfe/state_write.go:299, change the call of the upload method of the workspace service to the merge method of concurrent-applies-merge-core (read, not changed), with the same four arguments. Change no other line of the function. Check: `go test ./internal/api/tfe/ -run TestClaimMergeAdapter -count=1` passes.
- [ ] 2.2 Add the NEW codes `StateVersionBaseSuperseded`, `StateVersionInstanceConflict` and `StateVersionWholeUnitLocked` to internal/errcode/catalog_stateversion.go, each with its catalog entry, and add the lines `state-version.base-superseded`, `state-version.instance-conflict` and `state-version.whole-unit-locked` in their place in the name order of internal/errcode/testdata/catalog/state-version.txt. Check: `go test ./internal/errcode/ -count=1` passes.
- [ ] 2.3 Add the NEW code `ClaimEnded` (`claim.ended`) with its catalog entry in NEW file internal/errcode/catalog_claim.go, and the line `claim.ended` in NEW file internal/errcode/testdata/catalog/claim.txt. Check: `go test ./internal/errcode/ -count=1` passes.
- [ ] 2.4 In `classifyInvalidState` (internal/api/tfe/errors.go:533), add the four cases of the table in design.md, section Contract. Check: `go test ./internal/api/tfe/ -run TestClaimMergeAdapter -count=1` passes.

## 3. User path

- [ ] 3.1 Add e2e step with real OpenTofu in NEW file e2e/concurrent_applies_merge_test.go, in which the job token of each runner job is the credential at create (`POST /api/v2/workspaces/{id}/state-versions`, Authorization header) and the capability in the upload URL is the credential at the PUT (`PUT /api/v2/state-uploads/{id}/{token}`, no Authorization header, as the real CLI sends it). Check: E2E step shows two overlapping apply periods in a fake cloud provider log, final state with both changes, and two new state versions.
- [ ] 3.2 Write docs page for merge behavior and strict cases in NEW file docs/guides/concurrent-applies-merge.md. Check: `make docs-lint` passes.
- [ ] 3.3 Run usability check of developer path: a person reads the docs page, copies each command and runs it against the e2e test server, on the routes ANY /api/v2/workspaces/{}/state-versions and ANY /api/v2/state-uploads/{}/{}, with the job token of a runner job as the credential at create and the capability in the upload URL as the credential at the upload. Check: the person reaches the end of the page with the commands of the page alone, and each refusal shows its exact error text. The result goes into the pull request body; the task fixes a gap in docs/guides/concurrent-applies-merge.md.

## 4. Definition of done

- [ ] 4.1 Run full check suite Check: `make check` passes with zero findings. Confirmed by: CI (the agent runs the fast checks only)
