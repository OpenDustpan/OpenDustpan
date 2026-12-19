Issue: #3552.

## Why

**Persona: Operator.** An operator sees `"damaged": 1` in the answer of `GET /api/dustpan/v1/namespaces/{namespace}/jobs`. The server never dispatches, expires or closes a damaged job, so the row stays until a person cancels it. The cancel route serves a damaged job (`POST .../jobs/{job_id}/cancel`), but it needs the job ID, and the list gives only a number. The operator cannot find the ID through the API, so the row cannot be canceled.

## What Changes

- The job list answers the new field `damagedJobs` with the list `rows`: one entry for each damaged row that `damaged` counts, with the job ID (`id`), the kind of the damage (`reason`), the state of the row (`state`) and the unit (`unit` with `id`, `tool` and `name`). Each value comes from a column of the row or from the inventory, never from the body. The same filter as for the count applies: only rows of units that the caller may list.
- `damaged` stays, and is the number of entries of `damagedJobs.rows`.
- The rows are in an object, not in an array at the top of the answer: the client generator refuses a paged list with a second array at the top (`internal/clientgen/parse_response.go`, `checkPage`).
- The API description gets the schema `DamagedJob` from its generator.
- The e2e step "list a damaged job" reads the list after the row is damaged and checks the ID, a reason and the unit.
- `docs/guides/jobs.md` and `docs/reference/jobs-api.md` describe the field and show how to find the ID to cancel.

## Evidence

The rest of the issue is on main 3ce8086 already:

- `resolveJob` maps a damaged row to 409 `job.damaged` (`internal/api/jobs/routes.go`, `errDamaged`), and the e2e step `aDamagedJobIsRefusedAndCanceled` (`e2e/jobs_api_test.go`) checks it.
- The cancel route calls the service method that calls `Store.CancelDamaged` with an audit entry (`pkg/job/service_cancel.go`), and the same e2e step cancels the damaged job.

Only the list lacked the ID and the reason: `listJobsResponse` had `Damaged int` alone (`internal/api/jobs/list.go`).

## ADR check

- No ADR names the shape of the job list. CLAUDE.md "A feature is complete only when a user can reach it" applies: the cancel of a damaged row needs its ID. ADR 73: until 1.0 the tool-neutral API can change; this change only adds a field. Conflict: none.

## Open questions

none

Questions that were considered:

- Can the list show a value of the damaged body? No. `job.DamagedRow` holds only columns and a reason that names the kind of the damage (`pkg/job/store.go`), and the unit name comes from the inventory.
- Does the list show a damaged row to a caller who may not read its unit? No. The filter of the count applies to the list, and `TestListJobsDamagedRowsFollowTheReadableUnits` checks each case.
