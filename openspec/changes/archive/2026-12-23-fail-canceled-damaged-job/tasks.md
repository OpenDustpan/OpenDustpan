## 1. Code

- [x] 1.1 End the damaged row as `failed` in `internal/store/jobstore/store.go`. Check: the conformance cases of a damaged job pass on SQLite and PostgreSQL.
- [x] 1.2 Answer `job.ReasonDamagedCancel` and write the state to the audit entry in `pkg/job/service_cancel.go`. Check: `TestServiceCancelsADamagedJob` passes.
- [x] 1.3 Name the unit and the state in the 409 `job.damaged`, after a check of `job:read`. Check: `TestDamagedRefusalChecksTheReadItself` and `TestDamagedJobAnswers409ForAReader` pass, and the e2e step "read a damaged job" passes.

## 2. Records and docs

- [x] 2.1 Update ADR 464 and `docs/guides/jobs.md`. Check: `make docs-lint` passes.
