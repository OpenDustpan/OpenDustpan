## 1. Refuse the jobs of a tool that no runner runs

- [x] 1.1 Refuse each tool other than OpenTofu in `jobPlanner.Plan` with `job.ErrUnsupported` (`pkg/dustpan/jobservice.go`). Check: `TestCheckRunnerToolRefusesToolsWithoutRunner` and `TestPlannerRefusesAPulumiStack` pass, and fail when the check is removed.
- [x] 1.2 Show the 422 and that no job is stored at the route. Check: the case "Pulumi stack plan" of `TestApplyStartRefusals` passes, and fails when the check is removed. The denied audit entry of `job.ErrUnsupported` is covered by `TestStartDeniedWritesTheAuditEntry` in `internal/api/jobs/start_test.go`.
- [x] 1.3 Add the e2e step "a start of a plan of a Pulumi stack" to `e2e/jobs_api_test.go`. Check: Confirmed by: CI.
- [x] 1.4 Keep the e2e proofs of the job token on the Pulumi API: start a workspace job and move it to the stack (`e2e/move_job.go`, `e2e/job_token_export_test.go`, `e2e/job_token_state_write_test.go`). Check: Confirmed by: CI.
- [x] 1.5 Update `docs/reference/jobs-api.md` and `docs/guides/run-triggers.md`. Check: `make docs-lint` passes.
