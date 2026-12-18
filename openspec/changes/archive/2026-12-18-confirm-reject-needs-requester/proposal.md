---
version: 1
---

Issue: #4216.

## Why

**Persona: namespace administrator.** The administrator gives a team the start action of plan jobs (`unit:run-plan`) and keeps `job:cancel` for a few people. The team expects that only a holder of `job:cancel` can stop a job that another person started.

Today a person who holds the start action of a job, and not `job:cancel`, can stop the job of another person. The person posts the verdict `reject` to the confirmation route of that job, and the job ends `rejected`.

Evidence on main:

- `pkg/job/service_confirm.go` (method `Confirm`): the requester check (`ErrNotRequester`) runs only for `VerdictApprove`. A `reject` skips it.
- `pkg/job/service_confirm_test.go` (case "rejection needs no step and no requester") asserts the gap.
- `internal/api/jobs/confirm.go` (method `confirmJob`): the handler has no requester check.

## What Changes

- The job service refuses each verdict on a confirmation, `approve` and `reject`, from a principal that is not `Job.StartedBy`, with `ErrNotRequester`. A job with no starter matches no one.
- The HTTP handler of the confirmation route makes the same check before it calls the service. It answers 403 with the code `access.denied` and writes one denied audit entry of the start action of the job.
- A holder of `job:cancel` who did not start the job stops it with the cancel route. The confirmation route does not take `job:cancel` in place of the requester.
- The requester still rejects with the start action only, with no fresh step and no plan binding.
- `docs/guides/jobs.md` says who can give a verdict on a confirmation.

Out of scope: the approvals route (it needs `job:cancel` for a rejection by another person already), the fresh step of a confirmation, and the stable ID of the starter.

Upgrade path: none. The API shape does not change.

## ADR check

**ADR 103, decision 9:** "Confirmation or its rejection | the person who asked, and the agent of a rejection | the start action".
- Effect: only the person who asked gives a verdict on a confirmation. Conflict: none.

**ADR 384, decision 2 (owner):** "The confirmation of a job, and its rejection by the person who asked, keep the start action (ADR 103 decision 9)."
- Effect: the requester keeps the start action. A rejection by another person on an approval gate needs `job:cancel`; this change does not let `job:cancel` stand in for the requester on a confirmation. Conflict: none.

**ADR 250:** each layer stops the attack alone.
- Effect: the service and the handler each check the requester, each with a hostile test. Conflict: none.

## Open questions

none

Questions considered and answered:

- Does a holder of `job:cancel` reject a confirmation of another person, as on the approvals route? No. ADR 103 decision 9 names the person who asked for a confirmation and its rejection. That person can still cancel the job with the cancel route.
