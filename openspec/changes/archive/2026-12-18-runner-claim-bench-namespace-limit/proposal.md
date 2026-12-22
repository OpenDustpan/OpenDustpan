---
version: 1
---

Issue: #2936.

## Why

**Persona: maintainer who measures the runner claim path.** `go test -run '^$' -bench RunnerClaim ./internal/store/sqlite` fails on every run with `create job = created false, too many open jobs: namespace acme has 1000 open jobs`. The benchmark queues one job for each iteration in one namespace. A claimed job is not terminal, so the namespace reaches `job.MaxOpenPerNamespace` (1000) when `b.N` grows past 1000. The runner claim has no number. `BenchmarkRecorderPutPlan` uses the same loop and fails in the same way above 1000 iterations.

## What Changes

- A test helper `hotpathFences` gives the fence for the next queued job. After each `job.MaxOpenPerNamespace` jobs, it makes a new namespace outside the timer.
- `BenchmarkRunnerClaim` and `BenchmarkRecorderPutPlan` use the helper. The timed code does not change.

Out of scope: a change of the open-job limit. The limit is product behavior and stays.

Upgrade path: none. Test code only.

## ADR check

No ADR touched. The change does not change product code (`git diff --stat origin/main -- ':!*_test.go' ':!openspec'` is empty).

## Open questions

none

Questions considered: close each job in the loop instead of a new namespace (refused: a close adds store work to the loop and changes what the claim sees); raise the limit for the test (refused: the limit is product behavior).
