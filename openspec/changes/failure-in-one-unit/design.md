## Context

The change order core records the end of each apply with `ObserveJob`. For a
change order with a discovery job, the apply of a unit starts only after its
dependencies succeeded (run-all-on-runner-dependency-gated-apply, which ADR 429 decision 4 withdrew). This change
ends the dependents of a failed apply `skipped`.

## Decisions

1. **Skip in the transaction of the failure.** The transaction of
   `ObserveJob` that records a failed apply, or of the start failure of an
   apply, marks the apply of each transitive dependent `skipped`, with the
   failed unit and its job. So no later sync can start the apply of a
   skipped unit: `applyOrder.ready` gives only units whose apply has no end
   value.
2. **A skipped apply is an end value that a constructor makes.** The
   unexported function `skipFrom(order applyOrder, failed unitID, job string)`
   gives the set of units to skip from the checked edges. The store writes
   only that set. A skip needs a failed unit, so no skip exists without its
   reason.
3. **The end of the change order is the existing rule.** A skipped apply
   counts as ended and not succeeded. When each apply ended, the store
   applies `jobs-ended-all-succeeded` or `jobs-ended-some-failed`, as ADR 190
   decision 10 says. The transition table does not change.

## Contract

Change order API, `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}`:
the apply of each unit gets the value `skipped`, and the field `skippedFor`:
`{"unit": "<stable unit ID>", "job": "<job ID, empty for a start failure>"}`.
The field is absent for every other value.

Schema (SQLite and PostgreSQL), the apply rows of the change order store: the
columns `skipped_for_unit_id` and `skipped_for_job_id`, both nullable, with a
check that both are empty unless the value is `skipped`, and that
`skipped_for_unit_id` is set when the value is `skipped`.

No new endpoint, exported Go function or error code.

## Layers

This change adds no guard of security code.

## Risks

- A partial apply changed real infrastructure in the units that applied. The
  guide says what a retry does.
- The change order core on main has no `skipped` apply value. This change adds it.
