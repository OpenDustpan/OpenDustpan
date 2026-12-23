## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and symbol on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 (Open: `selfservicetest.Run` passes on both dialects with a test double of `selfservice.UnitTx`. `RunUnitTx` needs the adapters of task 2.2.) Run `selfservicetest.Run` and `selfservicetest.RunUnitTx` against the NEW SQL request stores, in internal/store/sqlite/self_service_requests_test.go (NEW) and internal/store/postgres/self_service_requests_test.go (NEW). Check: TestSelfServiceRequestsConformance
- [ ] 1.2 Add failing service tests in internal/selfservicesvc/requests_test.go (NEW). Cover a bad input, a quota refusal, a blueprint of another namespace, a revision in flight and a missing action. Check: TestRequestsSubmit
- [ ] 1.3 Failing tests for the durable operations `self-service.start` and `self-service.quota`, in internal/selfservicesvc/requests_durable_test.go (NEW). Check: TestRequestsStartAndQuota
- [ ] 1.4 Failing handler tests for each route, the Idempotency-Key retry and conflict, the body limit and the denial audit, in internal/api/selfservice/requests_test.go (NEW). Check: TestRequestRoutes
- [ ] 1.5 Add the failing tests `TestRequestRefusedWithoutRunnerPool` in internal/selfservicesvc/requests_test.go for the requirements of a missing runner pool: the 409 answer with `runner.pool-required` and its errorArgs, and no write. One row: a caller without the action, in a namespace with no runner pool, gets the existing denial (403 or 404), never 409. A mutant that moves the pool check before the authorization check fails that row. One more row: a job start with no pool writes an audit entry with the code and leaves no queued job. Check: `go test ./internal/selfservicesvc/ -run 'TestRequestRefusedWithoutRunnerPool'` fails on main.

## 2. Build

- [x] 2.1 Add the request and revision tables to internal/store/sqlite/migrations/0168_baseline.sql and internal/store/postgres/migrations/0168_baseline.sql, the queries, and the adapters in internal/store/sqlite/self_service_requests.go (NEW) and internal/store/postgres/self_service_requests.go (NEW). Regenerate with `make generate`. Add both tables to the backup. End each revision in flight in the swap of a restore, give each revision a random key ID, and add the narrow view `selfservicestore.StateMarker` with its conformance cases. The view has no caller yet: task 2.6 has the wiring. Check: `go test ./internal/store/sqlite/ -run TestSelfServiceRequests` passes, and the same on PostgreSQL
- [ ] 2.2 Implement the adapters of `selfservice.UnitTx` and `selfservice.UnitProvisioner` for each tool, in internal/selfservicesvc/units.go (NEW). Check: `go test ./internal/selfservicesvc/...` passes
- [ ] 2.3 Implement the request service and the two durable handlers in internal/selfservicesvc/requests.go (NEW). The handler of `self-service.start` does nothing for a terminal revision, because a restore keeps an operation that did not end. A job of a revision that a restore ended never dispatches a phase that changes: the server cancels it or refuses its dispatch. Until then, `job.reconcile` could dispatch a restored job that was queued in the backup. Test a queued job of a restored revision. The handler of `self-service.quota` waits for the end of the job, and settles the reservation of a failed create whose unit has state. The test of the settle gives the restored unit a state, because the restore tests of task 2.1 give it none. The handler puts the reason in its audit entry only after `selfservice.ClipReason`. Test each one after a restore. Check: `go test ./internal/selfservicesvc/...` passes
- [ ] 2.4 Add the error codes `self-service.check-failed`, `self-service.request-in-flight` and `self-service.request-not-found` to internal/errcode/catalog_selfservice.go. Check: `go test ./internal/errcode/...` passes
- [ ] 2.5 Add the request routes with their actions and audit, in internal/api/selfservice/requests.go (NEW), and declare them in the route table of internal/api/selfservice/selfservice.go. The read of a revision returns its reason and its failures, so a person reads that the result of a restored revision is unknown. Check: `go test ./internal/api/selfservice/...` passes
- [ ] 2.6 Wire the request store, the service and the routes in pkg/dustpan/selfservice.go, pkg/dustpan/builtin_stores.go and internal/servertest/servertest.go. Check: `POST /api/dustpan/v1/namespaces/{namespace}/self-service/requests` (NEW) makes a unit seen in `GET /api/dustpan/v1/namespaces/{namespace}/units`. Open from the lead decision of 2026-12-23: no state write calls `StateMarker.MarkApplied` yet, so no state write applies a revision. The wiring needs these parts:
  - The state statement of each dialect returns whether a request owns the unit, so a unit with no request adds no round trip. Check: the round-trip budgets of the state writes in internal/servertest do not change.
  - The state write carries its principal and the success of the tool. Today `identity.StateOrigin` has only the job and the commit.
  - On PostgreSQL, a state write that can mark takes the lock of the audit appends at its start. An upgrade of its shared lock can deadlock.
  - The store publishes the start of `self-service.quota` after the commit.
  - A failure of the mark or of its entry fails the state write of the real tool path. Check: a test for each tool.

## 3. Side effects

- [ ] 3.1 Set the round-trip budgets of each new request flow, in `internal/servertest/roundtrips_test.go`, `internal/servertest/roundtrips_model_test.go` and `internal/servertest/roundtrips_conflict_test.go`. Check: the named files change in the same pull request
- [ ] 3.2 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request.

## 4. Definition of done

- [ ] 4.1 The route test lists each route with its actions. Check: `go test ./internal/api/selfservice/ -run TestRoutes` passes
- [ ] 4.2 Turn on the skipped steps of e2e/path_self_service_test.go for the real Pulumi CLI and OpenTofu. Submit through the NEW POST route with an access token. Get 422 for a bad input. See a runner apply the unit. Check: `make e2e` passes on SQLite and PostgreSQL.
- [ ] 4.3 Write the guide docs/guides/request-a-unit-from-a-blueprint.md (NEW), list the routes in docs/reference/self-service-api.md, say that after a restore the result of a revision with the reason `restored` is unknown and that a person must compare the infrastructure with the state before a new submit, promise no revision from Git (lead decision, 2026-12-23: an RFC settles these before a change builds Render), and run each command of the guide in e2e/request_a_unit_docs_test.go (NEW). Check: `make docs-lint` passes and the docs test passes.
- [ ] 4.4 Usability check from the docs page alone. Check: each error names one command.
- [ ] 4.5 Run make check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
