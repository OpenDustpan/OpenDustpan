## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the implementer's notes (the pull request body) before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 Check the manual start route with `TestStartResolvesFromSettings` in `pkg/dustpan/jobservice_internal_test.go` (#5681). A start uses the stored location and pool. Unauthorized overrides return 403 and a missing location returns 422. Neither creates a job. A manual lock returns 201 and queues the job with wait reason `locked` and no dispatch (ADR 213, decision 10).
  - [ ] Test the manual plan with a profile, stored steps on the unit and scheduled starts separately.
    - [x] `TestStartSnapshotsProfileSteps` checks the profile ID, revision, digest, plan steps and time limit on the saved job. After profile removal the next manual start returns 409 and creates no job or dispatch.
    - [ ] Check steps stored directly on the unit without a profile.
    - [ ] Check that a scheduled start uses the stored inputs.
- [x] 1.2 Extend `pkg/trigger/readcheck_test.go` to check the next read after grant or run-as principal loss. `TestTriggerOutputReadDeniesAfterGrantLoss` removes each manual caller and saver grant separately. `TestFollowsReadLosesRunAs` checks the bound service with `CheckFollowsGrants` only. Neither test starts a job. Both pass with the existing guards and fail when the corresponding guards are removed. Check: `go test -p 2 ./pkg/trigger -run '^(TestTriggerOutputReadDeniesAfterGrantLoss|TestFollowsReadLosesRunAs)$'`.
- [x] 1.3 Write a failing role test for the role mapping in pkg/access/planner_role_test.go. Check: TestJobActionsInBuiltInRoles fails on main (main lacks NEW `TestJobActionsInBuiltInRoles`; the nearest test on main is pkg/access/planner_role_test.go:13)

## 2. Build

- [ ] 2.1 Add a stable profile ID to unit settings. Validate it on the settings write path and test that it round-trips through the API and both stores. Use the ID, never the profile name.
  - [x] Check the profile ID and positive revision number at the settings write and job start. Check the exact profile and revision before a phase. See `TestExecutionRevisionIdentity` and `TestUsableRequiresExactRevision` in `internal/unitsettingssvc`.
  - [x] Location, pool and steps already pass through `internal/api/settings/serve.go` and `internal/unitsettingssvc`. `pkg/unitsettings/validate.go` checks them. Check with `go test ./pkg/unitsettings/... ./internal/unitsettingssvc ./internal/api/settings` and `TestUnitSettingsConformance` on SQLite and PostgreSQL.
- [ ] 2.2 Wire the read check into the output read handlers in pkg/dustpan/triggers.go. Check: go test ./pkg/dustpan
- [x] 2.3 Add the actions to the built-in roles in pkg/access (done by the change builtin-roles-job-actions). Check: go test ./pkg/access -run TestActionsWithoutRoutesAreUnclassified

## 3. Side effects (computed from main)

- [x] 3.1 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [ ] 4.1 Complete the binary test of job-token output reads for trigger starts.
  - [x] For a manual fire, `TestManualTriggerJobOutputs` passed on SQLite and PostgreSQL with `E2E_SERVER=binary`. The job token reads the shared outputs. In separate cases, revoke only the saver's grant or only the caller's grant. The next request gets the same 404 as an unknown unit and one denied audit entry. Restore the grant and read the same state with the same token.
  - [ ] Automatic starts remain outside this proof. The inventory output route refuses jobs with `job.SourceTrigger` before it resolves the producer. A manual fire of a schedule does not test an automatic start.
- [ ] 4.2 Write the docs page docs/guides/unit-settings-pool.md (NEW) and the usability check from the page alone. Check: make docs-lint.
- [ ] 4.3 Run the full check. Check: make check with zero findings. Confirmed by: CI (the agent runs the fast checks only).
