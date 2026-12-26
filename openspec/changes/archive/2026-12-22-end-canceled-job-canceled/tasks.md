## 1. Domain

- [x] 1.1 Add `Job.ChangeBegan` in `pkg/job/phase.go` and use it in `pkg/job/claimer.go`. Check: `TestChangeBegan` passes, and the conformance case "a failed phase before the change" passes on each store.
- [x] 1.2 Guard: missing and unknown records count as a change. Removal test: the cases "an apply phase with no record" and "an unknown step" of `TestChangeBegan` fail without it. The guard decides a state and denies no caller, so it writes no denial entry.
- [x] 1.3 Write the reason of the cancel in `pkg/job/service_cancel.go`, with `job.SetsReason` in `pkg/job/state.go`. Check: `TestCancelReason` and the conformance cases of the finish during a cancel pass.
- [x] 1.4 End a plan job that succeeds during a cancel as `canceled`, and keep its plan. Check: the conformance cases "a plan is stored during a cancel" and of the finish during a cancel pass on each store.

## 2. Records and docs

- [x] 2.1 Write ADR 464 with its links. Check: `make docs-lint` passes.
- [x] 2.2 Update `docs/guides/job-cancel.md`. Check: `make docs-lint` passes.
