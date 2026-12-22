## 1. Port and conformance

- [x] 1.1 Add `ListClaimJobs` to `workspace.ClaimStore` with the conformance case "list the jobs of the claims". Check: `go test -run TestClaimStoreConformance ./internal/store/sqlite/ ./internal/store/postgres/` and `go test -run TestMemoryClaimStoreConformance ./pkg/workspace/`.
- [x] 1.2 Add the cause to `EndClaimsByJob` and `ReleaseByJob`, with the cause `ClaimEndedByLostRun` and the conformance case "release by job for a lost run". Check: the same tests.
- [x] 1.3 Guard: each store refuses an unknown cause. Removal test: conformance case "release by job refuses an unknown cause" (a job with no claim, so no other layer runs). Denial entry: the case checks that the claim keeps only its accept entry; a refused cause writes no audit entry, because it is a fault of the code and not of a caller.
- [x] 1.4 Guard: the registry refuses an unknown cause. Removal test: `TestReleaseByJobRefusesAnUnknownCauseBeforeTheStore`.
- [x] 1.5 Guard: the audit entry refuses an unknown cause. Removal test: `TestClaimEndEntryRefusesAnUnknownCause`.

## 2. Sweep

- [x] 2.1 The claim expiry run ends the claims of the jobs whose current phase holds no live durable claim. Check: `TestLapsedClaimsEndTheClaimsOfJobsWithNoLiveRun`, `TestClaimSweeperEndsLapsedJobClaims`.
- [x] 2.2 Guards: a terminal job, a job of another namespace, an operation that does not run, has no owner or expired, and a phase out of range end the claims; a failed read keeps them. Removal tests: the cases of `TestLapsedClaimsEndTheClaimsOfJobsWithNoLiveRun`.
- [x] 2.3 Bound and paging. Check: `TestLapsedClaimsKeepTheBudgetAndPage`, `TestLapsedClaimsSurviveStoreFailures`.

## 3. Docs and check

- [x] 3.1 Update `docs/guides/claims.md` and `docs/guides/refused-claims.md`. Check: `make docs-lint`.
- [x] 3.2 Each guard fails a test when removed (mutation table in the pull request).
- [x] 3.3 `make test-changed` passes.
