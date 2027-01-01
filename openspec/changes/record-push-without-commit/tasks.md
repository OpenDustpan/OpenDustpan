## 1. Code

- [x] 1.1 Add `DurableClaimer.EndWithoutPush`, `Job.NoPush` and `OperationEnd.NoPush` in `pkg/job`, with their conformance cases. Check: the cases "no push" pass on the memory store, SQLite and PostgreSQL.
- [x] 1.2 Write the record in the transaction of the end, and refuse a stored one that contradicts the job, in `internal/store/jobstore`. Check: `TestBodyNoPush` passes.
- [x] 1.3 Call `EndWithoutPush` in `internal/writebacksvc/deliver.go`. Check: `TestDeliverCanceledPushMadeNoCommit` and `TestDeliverDoesNotClaimNoPush` pass.
- [x] 1.4 Add the field `push` to the job in `internal/api/jobs/serve.go`. Check: `TestJobDocumentNamesThePush` passes.

## 2. Records and docs

- [x] 2.1 Update ADR 464, `docs/guides/job-cancel.md` and `docs/reference/jobs-api.md`. Check: `make docs-lint` passes.

## 3. End to end

- [ ] 3.1 Add an e2e step: the fake Git host refuses the push of a job, and the job reads `push.result` `not-made`. It needs the write-back steps of the change `write-back` on main. Check: `make e2e` passes.
