## 1. Failing tests

- [x] 1.1 Change the case "rejection needs no step and no requester" in `pkg/job/service_confirm_test.go` into hostile cases that expect `ErrNotRequester`.
- [x] 1.2 Add `TestJobActionRoutesConfirmRejectNeedsTheRequester` and `TestJobActionRoutesConfirmRejectByTheRequester` in `internal/api/jobs/confirm_redact_test.go`.

## 2. Implementation

- [x] 2.1 Check the requester for each verdict in `Confirm` (`pkg/job/service_confirm.go`), and update the contract in `pkg/job/store.go`.
- [x] 2.2 Check the requester in `confirmJob` (`internal/api/jobs/confirm.go`) and audit the refusal.
- [x] 2.3 Say who can give a verdict on a confirmation in `docs/guides/jobs.md`.

## 3. Check

- [x] 3.1 Add the e2e step `TestConfirmRejectNeedsTheRequester` (`e2e/job_confirm_reject_test.go`).
- [x] 3.2 A mutation check removes each guard and sees its test fail.
- [x] 3.3 `make test-changed` passes.
