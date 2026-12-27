## 1. The reader of the stored plan

- [x] 1.1 Add `ReadsDataSource` in the NEW file `internal/tofuplan/datasource.go`. Check: `go test ./internal/tofuplan -run TestReadsDataSource` passes. Removal tests of its guards: each case of `TestReadsDataSourceHostile` and `TestReadsDataSourceLimit`. It has no caller and no actor, so it writes no denial entry. Task 2.4 has the denial entry.
- [x] 1.2 Add the conformance suite of the port in the NEW package `internal/claimplan/claimplantest`. It is not in `pkg/`, because the SDK does not reach the port. Check: `make sdk-surface` passes with no new line in `internal/tools/sdksurface/baseline.txt`.
- [x] 1.3 Add the adapter in the NEW package `internal/claimplan`. Check: `go test ./internal/claimplan` passes. Removal tests of its guards: the conformance cases for another job, workspace and namespace, and `TestReaderHostile`. Task 2.4 has the denial entry.

## 2. The strict claim at the register route

- [x] 2.1 Add `strict_case` and `refusal_case` to `workspace_claims` in both baselines, the queries, the codec and the backup. Check: `sqlc diff` is clean and the claim suite passes on both stores. Removal test: a row with an unknown case does not decode. Denial entry: task 2.4.
- [x] 2.2 Decide the case in `ClaimRegistry.Register` (NEW test `TestRegisterStrictHostile`). Check: a reader that errors and no reader each give a strict claim. Removal test: `TestRegisterStrictHostile`. Denial entry: task 2.4.
- [x] 2.3 Refuse in both directions inside the claim transaction, and refuse a strict claim whose base is not the current state version. Check: the claim suite passes on both stores with a strict holder, a strict newcomer and two at once. Removal test: the same cases. Denial entry: task 2.4.
- [x] 2.4 Answer the refusal in `internal/api/runnerapi/claims.go`, block the job with the case in its reason, and add the fields to the claim list (NEW test `TestRegisterStrictClaimHostile`). Check: the test reads the 409, the blocked job, the case in the audit entry of the refused claim, and the denied audit entry of the blocked job. Removal test: `TestRegisterStrictClaimHostile`.
- [x] 2.5 Wire the adapter in `pkg/dustpan/runners.go`. `ClaimRegistryConfig` takes the port as an unexported interface. Check: `make sdk-surface` passes with no new line in `internal/tools/sdksurface/baseline.txt`.
- [x] 2.6 Describe the case in `docs/guides/claims.md` and `docs/guides/refused-claims.md`. Check: `make docs-lint` passes.
- [x] 2.7 Store the plan ID on the claim, and refuse the apply of a job whose newest plan is another one, in `ClaimRegistry.ApplyClaim` (NEW test `TestApplyClaimOfAnotherPlan`). Check: a job that planned again is refused before its apply. Removal test: `TestApplyClaimOfAnotherPlan`. Denial entry: `TestApplyClaimGateDeniesLostLease` reads the entry that each denial of the gate writes.
- [x] 2.8 Add the term "strict claim" to `GLOSSARY.md`. Check: `make docs-lint` passes.
- [x] 2.9 Add an e2e step with two jobs on a real server: the claim of a job whose stored plan reads a data source is refused while a claim with other addresses is live (NEW test `TestDataSourceClaimTakesTurns`). Check: `go test -tags e2e ./e2e -run TestDataSourceClaimTakesTurns` passes.
- [x] 2.10 End the old claim of a job in the claim transaction when the job registers a claim for a newer plan, with `ClaimTx.EndSuperseded` (NEW). Answer 503 and store nothing when the job store does not answer, or when the plan of the call is not the newest plan of the job. Check: the cases `new plan` of the claim suite pass on both stores, and `TestRegisterRetryReadsThePlanAgain` passes. Removal test: the same cases. The end writes an audit entry by the server. It is no denial, so it writes no denial entry.

## 3. The upload and the history

- [x] 3.1 Commit the state of a strict claim in the NEW file `pkg/workspace/claim_strict_upload.go` (NEW tests `TestStrictUploadHostile` and `TestStrictUploadRefusesAnotherCurrent`). Check: the tests send an ended claim, an older base, another lineage, a wrong serial and a managed change outside the claim. Removal test: the same tests. Denial entry: `TestDirectWriteDuringStrictClaim` reads the audit entry of a refusal by the merge.
- [x] 3.2 Refuse another write with 423 while a strict claim is live, with the holder and the case (an upload gets a fixed text that names neither), in the service and in the finalize of each store. Check: NEW test `TestDirectWriteDuringStrictClaim` in `internal/api/tfe`, and the claim finalize suite on both stores. Removal test and denial entry: the same test.
- [x] 3.3 Name the case in the history. Check: NEW test `TestStrictHistoryNamesCase` in `internal/api/tfe`.

## 4. Definition of done

- [x] 4.1 Add an e2e step with real OpenTofu: a job whose plan reads a data source is refused while another claim is live, a new job applies after that claim ends, and the history names the case. Check: `make e2e` passes.
- [x] 4.2 Add the docs page `docs/guides/strict-case-takes-turns.md`. Check: `make docs-lint` passes.
- [x] 4.3 Run the usability check from the docs page. Check: the pull request body holds the commands and their output.
- [ ] 4.4 Run the full check, then archive the change. Check: `make check` reports zero findings, and `make openspec-validate` passes.
