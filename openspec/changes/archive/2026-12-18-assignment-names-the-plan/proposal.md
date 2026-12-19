Issue: #2086.

## Why

**Persona: Runner operator.** A runner operator runs plan and apply jobs on a
runner pool. The launcher of an apply phase reads the part `plan-apply` through
`GET /runner/v1/session/plan/parts/{part}`, and ADR 131 decision 11 says that
it checks the SHA-256 of the part against the hash in the assignment. Today the
session exchange answers `plan: null` for every phase, so the assignment gives
the launcher no hash to check, and the launcher cannot know which parts the
plan has before it reads them.

The user path:

1. **API.** The launcher exchanges its handoff token at `POST /runner/v1/session`.
   The assignment of an apply phase names the plan of the job: its ID and the
   kind, size and hash of each part.
2. **API.** The launcher reads each part and compares the hash of the bytes with
   the hash of the assignment.
3. **Docs page.** `docs/reference/runner-api.md` states what the assignment holds.

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The job stored no plan in its plan phase. | The exchange gets 409 `plan-stale`, and the read of a part gets 404 `not-found`. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` |
| The stored plan is redacted or not valid. | The exchange and the read of a part get 409 `plan-stale`. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` |
| The job is not bound to the claim. | The exchange and the read of a part get 409 `claim-lost`. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` |
| A redaction deleted the plan. | The read of a part gets 404 `not-found`. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` |

Evidence:

- `internal/api/runnerapi/session.go` sets `Plan: nil` in both assignments on
  main (`rg -n 'Plan: *nil' internal/api/runnerapi/session.go` gives lines 868
  and 901).
- The issue comment of 2026-11-07 lists "The exchange still answers
  `Source: nil` and `Plan: nil`" as open.

## What Changes

- The session exchange of an apply phase fills `Assignment.Plan` from the plan
  that `planToApply` finds in the job of the claim: the plan of the plan phase
  right before the apply phase. `GET /session/plan/parts/{part}` reads the same
  plan.
- A plan phase, a sweep, and an apply phase with no plan phase right before it
  get no plan. An apply phase whose plan is missing, redacted or not valid, or
  whose job is not bound to the claim, fails closed with an audited denial.
- The reference page states the field.

Out of scope:

- `Assignment.Source` and the source paths. They need the server-side source
  snapshot, which another change owns.
- An e2e step that opens the session of an apply phase. `e2e/path_runner_apply_test.go`
  skips the apply half of the path on main, with the reason that names the
  missing features.

## ADR check

- ADR 131 decision 11 (owner-approved, as the ADR says: "The project owner
  approved every decision of this ADR"): "An apply phase reads the part
  `plan-apply` through its session. The launcher checks the SHA-256 of the part
  against the hash in the assignment, and refuses another hash (ADR 102
  decision 7)." This change puts that hash in the assignment. Changed by: ADR
  139 extends decision 6 only. Current rule: "this ADR, with ADR 139". Conflict:
  none.
- ADR 102 decision 7 (the hash check of a plan) is the rule that ADR 131 cites.
  This change adds no rule to it. Conflict: none.

## Open questions

none

Questions that were considered:

- Does the hash of `plan-apply` leak a secret? No. The read of the part already
  gives the same hash in `Dustpan-Content-SHA256` to the same session, and a
  SHA-256 does not give back the text.
- Which plan does a job with two plan phases name? The one of the plan phase
  right before the apply phase, as the claimer and the dispatch do.
- Does a plan phase get the plan of an earlier phase? No. Only an apply phase
  gets a plan. A unit test with phases plan, apply, plan shows it.
