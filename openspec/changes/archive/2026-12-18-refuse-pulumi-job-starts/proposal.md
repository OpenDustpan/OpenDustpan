Issue: #2185.

## Why

**Persona: Platform engineer.** A platform engineer starts a plan job of a Pulumi stack through the jobs API (`POST /api/dustpan/v1/namespaces/{namespace}/jobs` with `"tool":"pulumi"`). The server answers 201 and dispatches the job, but no runner runs the Pulumi CLI. The job stays `dispatched` until the reconcile expires it after the dispatch timeout (one day). The engineer is not told why nothing happens.

The owner decided on the issue (2026-12-17): "refuse a job start for a tool that has no e2e step and no runner that runs it. Today that is the Pulumi tool: the route answers a coded 4xx refusal (and writes the denial entry) until the e2e step and the runner path land."

## What Changes

- The job planner of the server refuses a job of each tool other than OpenTofu with `job.ErrUnsupported`, before it reads the code location or the pools. The start route answers 422 with the code `job.unsupported` and writes a denied audit entry with the reason "the server cannot start this job". This covers each start that goes through the planner: the jobs API, the drift API and the triggers.
- The Pulumi step tables (`planSteps`, `applySteps`, `destroySteps`) stay for the change that lifts the refusal, as the apply and destroy tables stay today.
- The e2e suite gets a step: a plan start of a live Pulumi stack answers 422 `job.unsupported`.
- The e2e tests of the job token on the Pulumi Cloud-compatible API (`TestJobTokenStackExport`, the Pulumi part of `TestJobTokenStateWrite`) can no longer start a job of a stack. They start a plan of a workspace and move the stored job to the stack with direct SQL (`e2e/move_job.go`) before a runner claims it.
- `docs/reference/jobs-api.md` and `docs/guides/run-triggers.md` say that a start for a Pulumi stack fails with 422 `job.unsupported`.

The second part of the fix in the issue (one per-tool planner that the runner validator also reads) is a refactor with no change of behavior. It is out of this change.

## Evidence

On main 3ce8086, `planSteps` has `case pulumiTool` (`pkg/dustpan/jobservice.go`), and no e2e test drives a runner that runs the Pulumi CLI:

```
$ rg -l '"tool":"pulumi"' e2e/ | xargs rg -l '"operation":"plan"'
e2e/job_token_export_test.go
```

That test uses a fake runner that only claims the job to get a job token. It runs no step.

## ADR check

- ADR 12 (accepted, not owner-tagged in the quoted line; current rule: this ADR with ADR 13, 15, 35, 209, 248, 305): "A tool is supported, and listed as such, only when the e2e suite drives its real CLI across a version matrix and the server passes those steps." The change refuses the jobs of a tool for which no runner runs the real CLI. Conflict: none.
- Owner decision on #2185 (2026-12-17), quoted above. The change follows it.

## Open questions

none

Questions that were considered:

- Do the drift API and the triggers also refuse a Pulumi stack? Yes. They use the same planner. The drift API refused a Pulumi stack already (no drift steps).
- Do the e2e proofs of the job token on the Pulumi API stay? Yes. They move a started workspace job to a stack in the database, because no route can start a job of a stack now.
