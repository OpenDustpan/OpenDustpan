# Tasks

## 1. The port

- [x] 1.1 Add `UnitSummary`, `ResourceChange`, `PlanValue`, `PlanReader`, `PlanRevealer`, `ErrPlanFormat` and `ErrPlanTooLarge` to the NEW file `internal/plansummary/plansummary.go`. Check: `TestMaskedValueHoldsNoContent` and `TestZeroPlanValueIsMasked`.
- [x] 1.2 Add `RunPlanReader` to the NEW file `internal/plansummary/plansummarytest/planreader.go`, with a secret, one change of each kind, an unknown action, an unknown value behind the limit, two identical updates, a plan that the reader cannot parse, and hostile marks. Check: a fake reader that leaks fails the suite.
- [x] 1.3 Add the term **Plan summary** to `GLOSSARY.md`. Check: `make docs-lint`.

## 2. The readers

- [x] 2.1 Read the OpenTofu plan in the NEW file `internal/tofuplan/summary.go`. Removal test of each guard: the marks, the shape of the marks, the unmarked copy, the size, the count, the depth, duplicate keys. Check: `RunPlanReader` passes with plans that OpenTofu made.
- [x] 2.2 Read the Pulumi preview in the NEW package `internal/pulumiplan`. The same guards. Check: `RunPlanReader` passes with previews that the Pulumi CLI made.

## 3. The routes

- [x] 3.1 Serve `GET .../plan/summary` in the NEW file `internal/api/jobs/plan.go`, with the error codes, the wiring in `pkg/dustpan/jobs.go` and the API description. Removal and denial entry test of each action. Check: `TestPlanSummary*`.
- [x] 3.2 Add the e2e step to `e2e/jobs_plan_test.go`, and the docs to `docs/guides/jobs.md` and `docs/reference/jobs-api.md`. Check: `make e2e` for `TestJobsAPI`.
- [x] 3.3 Serve `POST .../plan/reveal` in the NEW file `internal/api/jobs/plan_reveal.go`. Removal and denial entry test of `unit:read-secrets`, of the fresh authentication and of the audit write. Check: `TestPlanReveal*`.

## 4. The CLI

- [x] 4.1 Add `opendustpan job plan` in the NEW file `internal/cli/job_plan.go`. Check: `TestJobPlan*` and an e2e step with the binary.

## 5. Finish

- [x] 5.1 Usability check from the docs page alone. CI is green, and each step of `make check`
  that failed locally passes in a new run. Archive the change.
