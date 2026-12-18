## 1. Reason check and record

- [x] 1.1 Add `runner.CheckReleaseReason`, `runner.SafeReleaseReason` and `runner.MaxReleaseReasonBytes` (`pkg/runner/release_reason.go`). Check: `TestCheckReleaseReason`, `TestSafeReleaseReason`.
- [x] 1.2 Refuse a hostile reason at `checkRelease` and write the denied entry. Check: `TestReleaseClaimRefusesAHostileReason`.
- [x] 1.3 Add `runner.EventClaimReleased` with its audit rule, and write the entry after a plain release (`internal/api/runnerapi/claim_release.go`). Check: `TestReleaseClaimRecordsAnotherReason`, `TestRecordClaimReleaseCleansTheReason`, `TestEveryEventHasAnAuditRule`, `TestEveryAuditEventHasAProducer`.
- [x] 1.4 Regenerate `internal/tools/sdksurface/api.txt` with `go run ./cmd/sdksurface -write`.
- [x] 1.5 e2e: `TestCancelClaimedJob` sends a reason with LF (400, the job stays canceling), releases with `canceled`, and reads the entry `claim-released` through the audit API. Check: passes on SQLite and PostgreSQL.
- [x] 1.6 State the rules and the entry in `docs/reference/runner-api.md`. Check: `make docs-lint`.
- [x] 1.7 Mutation check of each guard. Check: each mutation fails its test (table in the pull request).
