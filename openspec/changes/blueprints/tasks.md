## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and symbol on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

### Acceptance gates for retries and restore

[Proposed RFC 154](../../../docs/rfc/0154-blueprint-retries-and-git-state.md)
tracks the conflicts in the [proposal](proposal.md#adr-check) (#6269, #6467).
The proposal's "none" does not resolve them. Task 2.1 covers store work only.
Keep tasks 2.3, 2.5, 2.6 and final acceptance open until the applicable
checks below pass. A draft RFC or a store test cannot close these items.
Run `TestSelfServiceRequestsRestoreInFlight` and `TestSelfServiceRequestsGuards`
on SQLite and PostgreSQL. Their shared cases in
`internal/selfservice/selfservicetest/requesttest/restore.go` and
`internal/selfservice/selfservicetest/requesttest/statewrite.go` check the
store boundary. The submit route and durable handlers need their own tests.

- [ ] 0.2 Reconcile ADR 115 decisions 5 and 6 and ADR 116 decision 5.
  Check the proposal, design items 5 and 11, Restore and the spec against
  the accepted key rules. Record an accepted amendment or bring the
  implementation into agreement. Test both stores with a lost reply,
  reservation transfer, a repeated restore and reuse of a revision number.
  Require one reservation per create, stable retries and distinct operations
  across restores. Check exact restore reasons and one audit entry per end.
- [ ] 0.3 For tasks 1.4 and 2.5 correct design item 7 before wiring.
  ADR 210 decision 6 and the shared middleware require 422
  `request.idempotency-key-reused` for changed input. The 409
  `request.idempotency-key-in-progress` is for concurrent use. Test both
  on the route. Recheck authority before replay. Test revocation, replacement,
  a crash after commit and replay after completion. Test that a failed
  `Completion.Finish` rolls back the submit. Require the same authorized
  result and no duplicate count, revision, reservation, start or job.
- [ ] 0.4 For tasks 1.3, 2.3 and 2.6 test job recovery before the job ID
  is saved and quota retry after a crash. Test each stale claim, wrong owner,
  namespace, revision key or reservation, malformed restored row and failed
  read alone. Cover immediate start, last approval, scheduled dispatch and
  background retries on both stores. Remove each guard in turn to prove the
  test fails. Require no protected lookup before authorization, no domain write,
  dispatch or success metadata on refusal and one denial with the exact
  scope and reason. Check that errors and audit fields hide foreign data.
- [ ] 0.5 For tasks 2.6 and 4.3 keep Git revisions without jobs outside
  the feature. Test that a final write without a job leaves the revision,
  quota and audit unchanged. Check that the guide promises no Git completion.
  Render stays separate. Its own plan must resolve ADR 116 decision 9 before
  implementation and test the accepted proof against missing, forged, stale,
  reused and mismatched evidence. Commit text alone never proves a write.

## 1. Failing tests first

- [x] 1.1 Run `selfservicetest.Run` and `selfservicetest.RunUnitTx` against the NEW SQL request stores, in internal/store/sqlite/self_service_requests_test.go (NEW), internal/store/postgres/self_service_requests_test.go (NEW) and self_service_units_internal_test.go (NEW) of both directories. Check: TestSelfServiceRequestsConformance and TestSelfServiceUnitTxConformance
- [x] 1.2 Add failing service tests in internal/selfservicesvc/requests_test.go (NEW). Cover a bad input, a quota refusal, a blueprint of another namespace, a revision in flight and a missing action. Check: TestRequestsSubmit
- [ ] 1.3 Failing tests for the durable operations `self-service.start` and `self-service.quota`, in internal/selfservicesvc/requests_durable_test.go (NEW). Check: TestRequestsStartAndQuota
- [ ] 1.4 Failing handler tests for each route, the Idempotency-Key retry and conflict, the body limit and the denial audit, in internal/api/selfservice/requests_test.go (NEW). Check: TestRequestRoutes
- [ ] 1.5 (Open: the service test passes, with the row for a caller without the action. The 409 answer with its errorArgs needs the route of task 2.5, and the row of a job start needs the handler of task 2.3.) Add the failing tests `TestRequestRefusedWithoutRunnerPool` in internal/selfservicesvc/requests_test.go for the requirements of a missing runner pool: the 409 answer with `runner.pool-required` and its errorArgs, and no write. One row: a caller without the action, in a namespace with no runner pool, gets the existing denial (403 or 404), never 409. A mutant that moves the pool check before the authorization check fails that row. One more row: a job start with no pool writes an audit entry with the code and leaves no queued job. Check: `go test ./internal/selfservicesvc/ -run 'TestRequestRefusedWithoutRunnerPool'` fails on main.

## 2. Build

- [x] 2.1 Add the request and revision tables to internal/store/sqlite/migrations/0168_baseline.sql and internal/store/postgres/migrations/0168_baseline.sql, the queries, and the adapters in internal/store/sqlite/self_service_requests.go (NEW) and internal/store/postgres/self_service_requests.go (NEW). Regenerate with `make generate`. Add both tables to the backup. End each revision in flight in the swap of a restore, give each revision a random key ID, and add the narrow view `selfservicestore.StateMarker` with its conformance cases. The view has no caller yet: task 2.6 has the wiring. Check: `go test ./internal/store/sqlite/ -run TestSelfServiceRequests` passes, and the same on PostgreSQL
- [ ] 2.2 (Open: the check of the rights of the requester on the collection, and the adapter of `UnitRemover`, which comes with the handler of `self-service.quota` in task 2.3.) Make the unit of a create and its record on the request in one transaction, for each tool, in internal/store/selfservicestore/units.go (NEW). A crash before the commit leaves no unit, and a second run makes one unit. Check: `go test ./internal/store/sqlite/ -run 'TestSelfServiceUnit'` passes, and the same on PostgreSQL
- [ ] 2.3 (Open: the request service with submit, read and list is done. The two handlers are open.) Implement the request service and the two durable handlers in internal/selfservicesvc/requests.go (NEW). The handler of `self-service.start` does nothing for a terminal revision, because a restore keeps an operation that did not end. A job of a revision that a restore ended never dispatches a phase that changes: the server cancels it or refuses its dispatch. Until then, `job.reconcile` could dispatch a restored job that was queued in the backup, and so could the last approval of the job (`Reconciler.DispatchQueued`). Test a queued job of a restored revision on both paths. The handler of `self-service.quota` waits for the end of the job, and settles the reservation of a failed create whose unit has state. The test of the settle gives the restored unit a state, because the restore tests of task 2.1 give it none. The handler gives the audit entry of a change a reason that `audit.ValidateReason` accepts: at most 500 characters and no hidden character, also no line break. `selfservice.ClipReason` does not give this, and the store refuses a change with such an entry, so the revision would stay in flight. The handler cuts the reason, and uses a fixed text for a reason that `audit.ValidateReason` still refuses, as `auditSafeBlockReason` in `pkg/job/claimer.go` does. Test a reason with many lines and one above 500 characters: each revision ends. The handler sends `applied` only after it read the job as `succeeded`: the store cannot see the result of a job, and a record with a cause ends the revision too. For an applied revision, the handler gives `selfservice.RecordApplied` the facts of the state version that closed the job, or the job with `NoWrite` when a runner job wrote none, and puts `Applied.Changes` in the audit entry. When the state write already applied the revision, `Change` gives `ErrConflict`: the handler reads the revision again and sends `applied` with the `Revision.Applied` that it read, and not with a new record. Test this order, and test that the audit log and the revision agree. The handler sets `NoWrite` only from a result of the job that says "no change". `pkg/job` has no such field today: `job.Job`, `job.Phase`, `job.PlanRef` and `job.Outcome` do not say it. Add it first, as ADR 213 decision 3 asks. The check of `unit_state.final_job` in the store sees only the last final writer, so it does not replace this field. A job that succeeds with no state write and does not say "no change" gets the cause `state-version-missing` and its job, from `selfservice.NewUnrecorded`. Test it. When the store refuses `NoWrite` with `selfservice.ErrStateWritten`, the job said "no change" but wrote the last final state of the unit. The handler then sends `applied` again in the same run, with `selfservice.NewUnrecorded`, the cause `facts-conflict` and the job, and with an entry that has its `Changes`. So the revision does not stay in flight, and a person sees the conflict. Test that the revision ends. Test each one after a restore. Check: `go test ./internal/selfservicesvc/...` passes
- [x] 2.4 Add the error codes `self-service.check-failed`, `self-service.request-in-flight` and `self-service.request-not-found` to internal/errcode/catalog_selfservice.go. Check: `go test ./internal/errcode/...` passes
- [ ] 2.5 (Waits for the two parts of "Depends on work that is not on main" in proposal.md. A route that can only end in a failure stays closed.) Add the request routes with their actions and audit, in internal/api/selfservice/requests.go (NEW), and declare them in the route table of internal/api/selfservice/selfservice.go. The read of a revision returns its reason and its failures, so a person reads that the result of a restored revision is unknown. The read of an applied revision returns the field `applied` with `origin` (`job`, `workload`, `unknown` or `not-recorded`), `stateVersion`, `subject`, `principalKind` (also `bootstrap-administrator`), `credential`, `tokenID` and `job`, with `noStateWrite` for a job that wrote none, and with `cause` for `not-recorded`. With a `cause`, the only other facts are `stateVersion` and `job`, when they are valid. The API description says what each origin proves, that `unknown` can be a CI or a workstation, what each cause means, and that a subject that starts with a quote is an escaped form. The API and the console escape line breaks and direction overrides in each text of `applied`, and do not rely on the safe form of the store. A test reads each origin and each cause, and one gives the API a raw line break and a right-to-left override. Check: `go test ./internal/api/selfservice/...` passes
- [ ] 2.6 (The wiring of the submit waits for the same two parts as task 2.5. The mark of a state write also waits for tasks 2.2 and 2.3.) Wire the request store, the service and the routes in pkg/dustpan/selfservice.go, pkg/dustpan/builtin_stores.go and internal/servertest/servertest.go. Check: `POST /api/dustpan/v1/namespaces/{namespace}/self-service/requests` (NEW) makes a unit seen in `GET /api/dustpan/v1/namespaces/{namespace}/units`. Open from the lead decision of 2026-12-23: no state write calls `StateMarker.MarkApplied` yet, so no state write applies a revision. The wiring needs these parts:
  - The state statement of each dialect returns whether a request owns the unit, so a unit with no request adds no round trip. Check: the round-trip budgets of the state writes in internal/servertest do not change.
  - The state write carries its principal (subject, kind, token ID and credential) and the success of the tool. Today `identity.StateOrigin` has only the job and the commit. An empty `identity.Principal.Credential` counts as an access token, so the wiring gives `access-token` for it. With an empty one, `MarkApplied` marks nothing, and a record for `Change` says `not-recorded`.
  - The final state version keeps its principal: in `unit_state` and in `job.Job.Closed`. Today both have only the version, the commit, the job and the time, so a request that follows its write-back job cannot say who wrote the state. The late close of a job reads `unit_state`, so the facts must be there too. Check: a write-back job that closes at once and one that closes late each give a request with the principal of the write.
  - The wiring sets `StateWrite.Bootstrap` from `principal.IsBootstrapIdentity`, before it changes an empty credential to `access-token`, and never from the subject. The final state version keeps this answer with its principal. Check: a state write of the bootstrap administrator that closes a write-back job gives the kind `bootstrap-administrator`. Today a job that a bootstrap administrator started gets no job token, because `requireStarter` in the job token store needs a stored principal. So the direct mark does not see this case yet.
  - Facts that the server cannot record give `not-recorded` with a cause and with the valid state version and job, and the state write passes. Check: a test for each tool.
  - On PostgreSQL, a state write that can mark takes the lock of the audit appends at its start. An upgrade of its shared lock can deadlock. The save uses `inSharedAppendTx` or an exclusive lock. The finalize of a locked workspace in `state_commit.go` uses a plain `inFencedTx` today, and `selfServiceMarker` refuses such a transaction. Check: a test that finalizes a locked workspace of a request.
  - The fences of the request service keep `namespace.ErrNotFound`. `namespaceFences` in `pkg/dustpan/stateguard.go` changes it to `gate.ErrNotFound`, and a denial would then tell that a namespace does not exist. Check: a denied submit through the wired service has one text for both.
  - The authorizer adapter maps the unit objects, and reads the grants of the caller one time for a list. Check: the checks of the actions of a list cause a fixed number of round trips. The service reads the requests in at most 11 more.
  - The adapter logs `selfservicesvc.ErrStoreFault` and answers with a fixed text, because its text can name a stored value. Check: a damaged row gives a 500 with no ID of a request.
  - The store publishes the start of `self-service.quota` after the commit. Today the marker does not publish it, so the end of a reservation waits for the next poll: a delay, and no loss.
  - A failure of the database or of the audit append fails the state write of the real tool path. Check: a test for each tool.
- [ ] 2.7 (Waits for the store of uploaded file sets and its job reference on main.) Give a rendered file set to a job as its source. The handler of `self-service.start` renders the files of the revision with the adapters of `internal/selfservice/render`, stores them in the store of file sets with their plain digest, and names them in the source of the job. Add no second store. Check: a test for each tool in which a runner job of a revision reads exactly the rendered files, and one in which a changed file fails the digest check.

## 3. Side effects

- [ ] 3.1 Set the round-trip budgets of each new request flow, in `internal/servertest/roundtrips_test.go`, `internal/servertest/roundtrips_model_test.go` and `internal/servertest/roundtrips_conflict_test.go`. Check: the named files change in the same pull request
- [ ] 3.2 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request.

## 4. Definition of done

- [ ] 4.1 The route test lists each route with its actions. Check: `go test ./internal/api/selfservice/ -run TestRoutes` passes
- [ ] 4.2 (Waits for task 2.6, for the start of an apply on a runner for each of the two tools, and for the rendered file set as a job source.) Turn on the skipped steps of e2e/path_self_service_test.go for the real Pulumi CLI and OpenTofu. Submit through the NEW POST route with an access token. Get 422 for a bad input. See a runner apply the unit. Check: `make e2e` passes on SQLite and PostgreSQL.
- [ ] 4.3 Write the guide docs/guides/request-a-unit-from-a-blueprint.md (NEW), list the routes in docs/reference/self-service-api.md, say that after a restore the result of a revision with the reason `restored` is unknown and that a person must compare the infrastructure with the state before a new submit, say how a request was applied and what each origin proves (`job`, `workload`, `unknown`, `not-recorded`), that `unknown` covers a workstation and a CI that uses a token, that a trust rule for the CI gives the better answer `workload`, and that "applied" does not mean that a runner did it, promise no revision from Git (lead decision, 2026-12-23: an RFC settles these before a change builds Render), and run each command of the guide in e2e/request_a_unit_docs_test.go (NEW). Check: `make docs-lint` passes and the docs test passes.
- [ ] 4.4 Usability check from the docs page alone. Check: each error names one command.
- [ ] 4.5 Run make check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
