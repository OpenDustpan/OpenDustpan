## Design

`jobPlanner.Plan` (`pkg/dustpan/jobservice.go`) calls `checkRunnerTool(unit.Tool())` after `checkPlanRequest` and before `stepsOf`. The check is an allowlist: only `opentofu` passes. Each other value, a known tool or not, gives `job.ErrUnsupported`. The settings planner calls the same `Plan`, so the starts with settings defaults also pass the check.

The start route maps `job.ErrUnsupported` to 422 `job.unsupported` and to a denied audit entry already (`internal/api/jobs/start.go`, `refusalReason`). No new error code is added.

The step tables of the Pulumi CLI stay. The change that adds a runner and an e2e step for the Pulumi CLI adds `pulumi` to the allowlist.

The e2e helper `MoveJobToStack` changes only the unit of the spec in the job body and the `unit_id` column. It decodes the body with `UseNumber`, so the numbers of the body stay as they were.
