## 1. Fix

- [x] 1.1 Add `hotpathFences`, which makes a new namespace after each `job.MaxOpenPerNamespace` queued jobs.
- [x] 1.2 Use it in `BenchmarkRunnerClaim` and `BenchmarkRecorderPutPlan`.

## 2. Check

- [x] 2.1 `go test -run '^$' -bench 'RunnerClaim|RecorderPutPlan' -benchtime 2500x ./internal/store/sqlite` passes.
- [x] 2.2 `go test -run '^$' -bench RunnerClaim -count=6 ./internal/store/sqlite` passes, numbers in the pull request.
