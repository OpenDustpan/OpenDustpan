## 1. Reason check and record

- [x] 1.1 Add `runner.CheckReleaseReason`, `runner.SafeReleaseReason` and `runner.MaxReleaseReasonBytes` (`pkg/runner/release_reason.go`). Check: `TestCheckReleaseReason`, `TestSafeReleaseReason`.
- [x] 1.2 Refuse a hostile reason at `checkRelease` and write the denied entry. Check: `TestReleaseClaimRefusesAHostileReason`.
- [x] 1.3 Add `runner.EventClaimReleased` with its audit rule, and write the entry after a plain release (`internal/api/runnerapi/claim_release.go`). Check: `TestReleaseClaimRecordsAnotherReason`, `TestRecordClaimReleaseCleansTheReason`, `TestEveryEventHasAnAuditRule`, `TestEveryAuditEventHasAProducer`.
- [x] 1.4 Regenerate `internal/tools/sdksurface/api.txt` with `go run ./cmd/sdksurface -write`.
- [x] 1.5 e2e: `TestCancelClaimedJob` sends a reason with LF (400, the job stays canceling), releases with `canceled`, and reads the entry `claim-released` through the audit API. Check: passes on SQLite and PostgreSQL.
- [x] 1.6 State the rules and the entry in `docs/reference/runner-api.md`. Check: `make docs-lint`.
- [x] 1.7 Mutation check of each guard. Check: each mutation fails its test (table in the pull request).

## 2. Fixes after the security review

- [x] 2.1 Test the append error of the entry `claim-released`: the answer is an error and the release stays. Check: `TestReleaseClaimFailsWhenTheReleasedEntryFails`.
- [x] 2.2 Test the check of the audit store of the record alone. Check: `TestRecordClaimReleaseRefusesNoAuditStore`.
- [x] 2.3 Remove the reason from the log line of a release, which no test could reach past the boundary check. The entry `claim-released` holds the reason.
- [x] 2.4 State the change of the answer in `docs/release-notes/unreleased.md`. Check: `make docs-lint`.
