## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add the cases tag key of 129 bytes and tag value of 257 bytes, and the accepted case of 128 and 256 bytes, to TestSweepReportReader in pkg/dustpan/sweep_report_internal_test.go. The bound is enforced at internal/unmanaged/report.go:327 (func checkTags). Check: the new cases pass on main. They are guards for bounds that main enforces, so they do not fail on main; remove the bound in checkTags locally and see them fail, then put it back.
- [ ] 1.2 Write TestUnknownReportVersionFailsTheSweep (NEW) in pkg/dustpan/sweep_report_internal_test.go. It sends a header with an unknown version through StoreSweepReport and expects ErrInvalidReport, a failed sweep and one audit entry. Check: the test passes on main; remove the version check in ParseHeader locally and see it fail.
- [ ] 1.3 Write TestBadHeaderCreatesNoBlob (NEW) in pkg/dustpan/sweep_report_internal_test.go. It sends a refused header and counts the blobs of the fixture blob store. Main starts the blob write before the header check at pkg/dustpan/sweep_report.go:396. Check: go test ./pkg/dustpan -run TestBadHeaderCreatesNoBlob fails on main
- [ ] 1.4 SECURITY. Write TestReportPoolCheckedAtIntake (NEW) in pkg/dustpan/sweep_report_internal_test.go. It changes the stored pool of a live claim to the jobs purpose, and in a second case to a pool of another namespace, then sends a report straight to the intake. Main checks only the live claim at intake, at pkg/dustpan/sweep_report.go:273 (func checkLiveClaim). It expects 409 claim-lost (durable.ErrClaimLost), a failed sweep and one audit entry. Check: go test ./pkg/dustpan -run TestReportPoolCheckedAtIntake fails on main

## 2. Build

- [x] 2.1 Read and check the header line before blobs.Put in pkg/dustpan/sweep_report.go. Give blobs.Put the checked line and the rest of the stream. Check: go test ./pkg/dustpan -run 'TestBadHeaderCreatesNoBlob|TestSweepReport' passes
- [x] 2.2 SECURITY. Check the pool of the claim at intake in pkg/dustpan/sweep_report.go, with the rule of CheckSweepClaim. Add a defense-in-depth comment that names the claim check, which it does not rely on. Check: go test ./pkg/dustpan -run TestReportPoolCheckedAtIntake passes
- [x] 2.3 Add the sweep poll and report round trips to internal/servertest: poll for a sweep, then PUT /runner/v1/session/sweep-report. Check: go test ./internal/servertest -run SweepReport passes
- [x] 2.4 Write the NEW guide docs/guides/runners.md: pick a sweep pool of the namespace, the report bounds, each refusal and its status. Add a sentence about the 409 claim-lost answer for the pool refusal to docs/reference/runner-api.md. Check: a reviewer runs each command of the guide as written. `make docs-lint` passes.

## 3. Side effects (computed from main)

- [ ] 3.1 Set the round-trip budget of the sweep poll and report flow in `internal/servertest/roundtrips_test.go`. Check: the named file changes in the same pull request

## 4. Definition of done

- [ ] 4.1 Confirm the wiring of the report route and its declared action. Check: TestRouteHookReadsTheScopeAndTheEnforcedFields passes
- [ ] 4.2 Add an e2e step in the NEW file e2e/sweep_claim_test.go, with its seed helper in the NEW file e2e/sweep_seed.go (it seeds a sweep target and a scan, and reads the status of the scan; no helper with this job exists in e2e/): a runner with a runner key polls and claims a sweep on /runner/v1, then sends a header with a scope outside the target to PUT /runner/v1/session/sweep-report. Expect 400 invalid and a failed sweep. Add `FakeLauncher.PutSweepReport` in e2e/launcher.go: it sends PUT /runner/v1/session/sweep-report with the header and body that the test gives. Check: make e2e step passes.
- [ ] 4.3 Run the usability check from the guide alone. Check: each error names its one command.
- [ ] 4.4 Run make check and make docs-lint. Check: make check with zero findings. Confirmed by: CI (the agent runs the fast checks only)
