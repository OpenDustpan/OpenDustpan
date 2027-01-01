## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [x] 1.1 Add failing service test for planner plan start in NEW file pkg/job/planner_role_test.go. Check: TestPlanAsPlannerStartsJob fails on main before the fix and passes after.
- [x] 1.2 Add failing service test for planner apply refusal in NEW file pkg/job/planner_role_test.go. Check: TestApplyAsPlannerGives403 fails on main before the fix and passes after.
- [x] 1.3 Add failing service test for planner destroy refusal in NEW file pkg/job/planner_role_test.go. Check: TestDestroyAsPlannerGives403 fails on main before the fix and passes after.
- [ ] 1.4 Add failing tests for the secrets of a plan job only from trusted code (the requirement of the spec, ADR 213 decision 2 as changed by ADR 353): a pinned hash, an unlisted branch and an unreadable source get no decrypt and no unmasked state read; a starter with `unit:read-secrets` and the head of a branch in `protectedBranches` on a trusted source get them. The rule is an opt-in setting (ADR 353 decisions 1, 2 and 6): also test that the default keeps the behavior of main and that the API shows the effective value. Check: the tests fail on main before the fix and pass after.
- [ ] 1.5 Depends on a stored display part: the default OpenTofu steps store the part `plan-apply` only, and the launcher on main uploads no plan part. No route reads the content of a plan (`job:read-plans` is in no route of `internal/api/jobs/routes.go`). Add failing service test for planner plan read in NEW file pkg/job/planner_role_test.go. Check: TestPlannerReadsMaskedPlan fails on main before the fix and passes after.
- [ ] 1.6 Depends on the change `change-order-core-api`: no `changeorder:*` action exists in `pkg/identity` on main. Add failing access test for changeorder:author through the stored planner grant in pkg/access/planner_role_test.go. Check: TestPlannerAuthorsChangeOrder fails on main before the fix and passes after.
- [x] 1.7 Check revocation after queue in `TestPlannerGrantRemovedKeepsJobRefusesReads`. The stored job stays queued until the lock ends. The reconcile can then dispatch it with its own grant. Without `job:read` the job stays hidden (404). With only viewer access, the plan read gives 403. `TestPlannerSummaryAfterQueue` also removes access during the read of a display part.
- [x] 1.8 Main already writes the audit entry of a start in the transaction of the queue insert: `Service.Start` passes the entries to `Store.Create` (`pkg/job/service_start.go`), and the store contract says that an error stores nothing and rolls back its audit entries (`pkg/job/store.go`). Check: the `jobtest` case "a failed change rolls back its audit entries" on SQLite and PostgreSQL.
- [x] 1.9 Main already refuses an unknown operation with 400 `job.invalid` and creates no job. The text names the known operations plan, apply, destroy and refresh (`internal/api/jobs/start.go`). Check: `TestStartRefusesBadRequests` cases "an unknown operation", "an operation in capitals" and "control in apply" (`internal/api/jobs/start_test.go`), and the case "unknown operation" with 0 jobs in `pkg/job/service_test.go`.
- [ ] 1.10 Add the e2e step for plan success, masked read, apply 403 and destroy 403 in NEW file e2e/planner_role_test.go. The route is declared in internal/api/jobs and adapted in the same package. Route: POST /api/dustpan/v1/namespaces/{namespace}/jobs. Credential: personal access token of a planner principal. BLOCKED by the real runner pool e2e of the runners items listed in depends_on. Check: The e2e step fails on main before the fix and passes after, once the runner e2e exists.

- [ ] 1.11 SECURITY. Add a hostile test for each layer of the decrypt check: the start (a pinned hash never sets the trusted flag; main has `TestStartRefProtectedPinnedRevision`), the job token decrypt and the unmasked state read (a hash, an unlisted branch, an unreadable source policy, an unknown Git host rule and a revoked `unit:read-secrets` get no secret). The rule is an opt-in setting (ADR 353 decisions 1, 2 and 6): also test that the default keeps the behavior of main and that the API shows the effective value. Check: each test fails when its guard is removed.

## 2. Implementation

- [x] 2.1 Wire operation-to-action check in job start path in NEW file pkg/job/operation_actions.go. Route: POST /api/dustpan/v1/namespaces/{namespace}/jobs. Declare the route in the existing file internal/api/jobs/routes.go and extend it for the operation check. Adapt the route in the existing file internal/api/jobs/start.go and extend it for the operation check. Check: Route test lists POST jobs with unit:run-plan for plan, the apply action for apply, the destroy action for destroy, and 400 for unknown operations.
  - The service already maps operations by executor and purpose. The handler uses that mapping for runner jobs. The server still refuses unsupported operations. The tests use stored grants and a recording job store.
- [x] 2.2 Main already records the decision and the audit entry together (see 1.8). The line in the first text (`pkg/job/service.go:136`) is the comment of `GateGuard`, not the start. Check: as 1.8.
  - The final grant and starter ID reads precede each create attempt. A change between those reads and the store transaction can still race the write. This slice does not change later dispatch or runner claims.
- [ ] 2.4 SECURITY. Build the check of ADR 213 decision 2 at each decrypt of the job token and each unmasked state read of a plan job. A read of a commit hash from the request is not the rule: ADR 213 decision 2 says that such a commit never passes. The rule is an opt-in setting (ADR 353 decisions 1, 2 and 6): also test that the default keeps the behavior of main and that the API shows the effective value. Check: the tests of 1.4 and 1.11 pass.
- [ ] 2.3 The page exists as `docs/guides/planner-role.md`, with the workstation caveat. It has no command and no e2e step runs it, and its section "Secrets in a plan job" states a rule that main does not enforce yet (see 2.4). Write docs page for the planner role with the workstation caveat in docs/guides/planner-role.md. Check: Docs page runs as written and warns that workstation plans read state with state actions outside this role. Confirmed by: CI (an e2e step in the NEW file e2e/planner_role_2_docs_test.go runs each command of the docs page against the e2e test server).

## 3. Side effects (computed from main)

- [x] 3.1 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [ ] 4.1 Run full check suite. Check: `make check` reports zero findings.
- [ ] 4.2 Run the e2e step on both stores. Check: E2E step on POST /api/dustpan/v1/namespaces/{namespace}/jobs with a personal access token of a planner principal runs against the real server over TLS on SQLite and PostgreSQL.
- [ ] 4.3 Agent pre-run (human run-through in person-steps (planner-role-2 4.3)): Complete usability check. Check: Persona completes plan from docs page alone. Record the transcript in the pull request body.
