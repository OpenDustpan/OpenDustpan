## 1. List the damaged job rows

- [x] 1.1 Answer `damagedJobs.rows` with the ID, the reason, the state and the unit of each damaged row that the caller may list (`internal/api/jobs/list.go`). Check: `TestListJobsListsDamagedRows` and `TestListJobsDamagedRowsFollowTheReadableUnits` pass.
- [x] 1.2 Regenerate the API description. Check: `go test ./pkg/dustpan -run TestAPIDescriptionGolden` passes.
- [x] 1.3 Add the e2e step "list a damaged job" (`e2e/jobs_api_test.go`). Check: Confirmed by: CI.
- [x] 1.4 Describe the field in `docs/guides/jobs.md` and `docs/reference/jobs-api.md`. Check: `make docs-lint` passes.
