## 1. The reader of the stored plan

- [x] 1.1 Add `ReadsDataSource` in the NEW file `internal/tofuplan/datasource.go`. Check: `go test ./internal/tofuplan -run TestReadsDataSource` passes. Removal tests of its guards: each case of `TestReadsDataSourceHostile` and `TestReadsDataSourceLimit`. It has no caller and no actor, so it writes no denial entry. Task 2.4 has the denial entry.
- [x] 1.2 Add the conformance suite of the port in the NEW package `internal/claimplan/claimplantest`. It is not in `pkg/`, because the SDK does not reach the port. Check: `make sdk-surface` passes with no new line in `internal/tools/sdksurface/baseline.txt`.
- [x] 1.3 Add the adapter in the NEW package `internal/claimplan`. Check: `go test ./internal/claimplan` passes. Removal tests of its guards: the conformance cases for another job, workspace and namespace, and `TestReaderHostile`. Task 2.4 has the denial entry.

## 2. The strict claim at the register route

- [ ] 2.1 Add `strict_case` and `refusal_case` to `workspace_claims` in both baselines, the queries, the codec and the backup. Check: `sqlc diff` is clean and the claim suite passes on both stores. Removal test: a row with an unknown case does not decode. Denial entry: task 2.4.
- [ ] 2.2 Decide the case in `ClaimRegistry.Register` (NEW test `TestRegisterStrictHostile`). Check: a reader that errors and no reader each give a strict claim. Removal test: `TestRegisterStrictHostile`. Denial entry: task 2.4.
- [ ] 2.3 Refuse in both directions inside the claim transaction, and refuse a strict claim whose base is not the current state version. Check: the claim suite passes on both stores with a strict holder, a strict newcomer and two at once. Removal test: the same cases. Denial entry: task 2.4.
- [ ] 2.4 Answer the refusal in `internal/api/runnerapi/claims.go`, block the job with the case in its reason, and add the fields to the claim list (NEW test `TestRegisterStrictClaimHostile`). Check: the test reads the 409, the blocked job and the audit entry of the refusal with the outcome denied. Removal test: `TestRegisterStrictClaimHostile`.
- [ ] 2.5 Wire the adapter in `pkg/dustpan/runners.go`. `ClaimRegistryConfig` takes the port as an unexported interface. Check: `make sdk-surface` passes with no new line in `internal/tools/sdksurface/baseline.txt`.
- [ ] 2.6 Describe the case in `docs/guides/claims.md` and `docs/guides/refused-claims.md`. Check: `make docs-lint` passes.

- [ ] 2.7 Store the plan ID on the claim, and refuse the apply of a job whose newest plan is another one, in `ClaimRegistry.ApplyClaim` (NEW test `TestApplyClaimOfAnotherPlan`). Check: a job that planned again is refused before its apply. Removal test: `TestApplyClaimOfAnotherPlan`. Denial entry: the test of the session route reads the entry of the denied apply.
- [ ] 2.8 Add the term "strict claim" to `GLOSSARY.md`. Check: `make docs-lint` passes.

## 3. The upload and the history

- [ ] 3.1 Commit the whole document of a strict claim in `pkg/workspace/claim_merge.go` (NEW test `TestStrictUploadHostile`). Check: the test sends an ended claim, an older base, another lineage, a wrong serial and a managed change outside the claim. Removal test: `TestStrictUploadHostile`. Denial entry: the same test reads the audit entry of each refusal.
- [ ] 3.2 Refuse another write with 423 while a strict claim is live, with the holder and the case. Check: NEW test `TestDirectWriteDuringStrictClaim` in `internal/api/tfe`. Removal test and denial entry: the same test.
- [ ] 3.3 Name the case in the history. Check: NEW test `TestStrictHistoryNamesCase` in `internal/api/tfe`.

## 4. Definition of done

- [ ] 4.1 Add an e2e step with real OpenTofu: a job whose plan reads a data source is refused while another claim is live, a new job applies after that claim ends, and the history names the case. Check: `make e2e` passes.
- [ ] 4.2 Add the docs page `docs/guides/strict-case-takes-turns.md`. Check: `make docs-lint` passes.
- [ ] 4.3 Run the usability check from the docs page. Check: the pull request body holds the commands and their output.
- [ ] 4.4 Run the full check, then archive the change. Check: `make check` reports zero findings, and `make openspec-validate` passes.

## 5. Automatic continuation (#4144)

These tasks remain open even if the upload test in 4.1 passes. Complete them before archive. For each guard below, remove just that guard and run its named test with all other conditions valid. Use fixed clocks and barriers. Assert the exact refusal and zero unintended writes, dispatches, success entries or metadata. For each new admission denial assert one denied entry per decision on the trusted namespace, unit and actor with the stated reason. Never take the scope from a suspect row. A duplicate delivery adds no second decision.

- [ ] 5.1 After #5666, add the wait write and ordered reader to the claim port, conformance suite and both SQL stores. Wire the real register path. Removal and denial tests `TestStrictWaitRegister` and `TestStrictWaitStore` cover 409 `claim-overlap` in both directions with and without a shared address, one existing refusal audit, ordinary overlap with no wait, rollback, replay, cross-owner, wrong namespace, job, plan or holder and malformed restored rows. Reject inconsistent bindings as `invalid-wait`. Check that a reopened store returns the same FIFO head.
- [ ] 5.2 Reconcile block and release. Removal and denial test `TestStrictWaitRecovery` covers both stores, release before block, stale fences, missing holders, another live holder, two contenders, loss of a commit reply and restart. Expect `invalid-wait` for conflicting identities and no denial for a valid wait still held. Add shared FIFO tests with #4120 for plain release, expiry and force-unlock.
- [ ] 5.3 Connect fresh admission, atomic creation and dispatch. Removal and denial test `TestStrictSuccessorAdmission` exercises real manual, scheduled, background and retry paths at each boundary. Vary authority, policy, cancellation, base, approval and failed reads independently. Check reasons `access-denied`, `policy-denied`, `cancelled`, `stale-base`, `approval-required` and `unavailable` respectively. Assert no protected lookup after access fails, one successor under contention, fresh tokens and no inherited apply.
- [ ] 5.4 Expose the wait and both links. Removal and denial test `TestStrictWaitJobRead` uses real handlers with synthetic IDs, names, errors and metadata in both directions. Compare hidden links with absent links, including status and body. Check no denial for an omitted optional field and one scoped `access-denied` entry for a forbidden job read. Check authorized links preserve the distinct actor and job identities.
- [ ] 5.5 Extend 4.1 after #5783. Submit D once. Observe the visible wait, restart, release A and poll D for E without a second submission. Verify D stays blocked, its token fails with 401, E has one new ID, a fresh plan on A's version and a new claim. Prove zero apply calls before fresh approval, then check the approved apply starts after release and history names E and the case. Check `make e2e` and the guide in 4.2.
