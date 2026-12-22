---
version: 7
---

Issue: #1212.

## Why

**Persona: namespace administrator.** A namespace administrator sets a schedule so a stack or workspace plans itself each period. Today no tick exists, so no schedule fires.

The user path this change must make work:

1. **API.** Save a schedule trigger on a unit with a preset or a 5-field UTC expression.
2. **Server start.** Wait for the minute tick. The server claims the due slot once and starts one plan job with source kind schedule.
3. **CLI.** Read the job, its plan and its gate decision as for any scheduled job.
4. **Docs page.** Follow the docs page to set the frequency and to read the next slot.
5. **E2e.** Run the e2e step that saves a daily trigger and reads one scheduled plan job.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A scheduled start is refused, for example because of a missing grant or pool | The trigger shows the refused delivery and its reason. After 5 refused slots in a row it shows the pause. Remove the reason, then resume the trigger. | `POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}/resume` |
| Save refuses a frequency below one hour or a never-run expression | Trigger save refused: the frequency is below one hour or never runs. Use a preset or a 5-field UTC expression with an interval of one hour or more. | `POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` |
| Scheduled job waits for approval or gate decision | The job waits as any scheduled job waits. Read the job to see the gate. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| A schedule trigger save fails with 409 `runner.pool-required`. | The namespace has no runner pool for jobs, so the schedule cannot start a plan. Make a pool, then save the trigger again. | `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools` |

Evidence for the claims above:

- `ClaimDue` moves the next slot with an audit entry and leaves no record of a missing job. No production code calls it. Proof: `internal/store/triggerstore`, `ApplyClaim`.
- No trigger.schedule durable schedule exists in code. Proof: rg -n -F --glob '!*_test.go' 'trigger.schedule' pkg internal cmd matches 0
- Dispatcher.Scheduled exists with a conformance harness. This change removes it, because the delivery worker starts the plan. Proof: pkg/trigger/triggertest/dispatcher.go:230: first, err := h.Dispatcher.Scheduled(t.Context(), acme, "s1", slot)
- The drift schedule has a frequency check that the cron code must stay consistent with. Proof: pkg/drift/policy_test.go:10 TestFrequencyValidate

## What Changes

- `ClaimDue` selects the slot in the store and writes one pending delivery in the transaction that moves the next slot
- The delivery worker of the follows triggers serves the deliveries, with the same waits and classes of errors
- A pause after 5 refused slots in a row, shown on the trigger, and a resume route
- Durable schedule trigger.schedule that ticks each minute with one catch-up run
- Add a cron package with parser, Next, presets and hash spread, shared with the drift schedule
- Save check in internal/api/triggers: minimum interval of one hour and no never-run expression
- Docs page for schedule triggers

Out of scope:

- Push triggers, follows triggers and run order
- TFE-compatible view of triggers
- Auto-apply from a schedule; a trigger starts a plan only
- Drift schedules, which keep their own setting
- The 20-triggers-per-unit limit, enforced at save by run-triggers

Depends on:

- run-triggers
- write-state-version-unit-state-follows-trigger-start (the delivery worker, `StartForDelivery` and `CreateForDelivery`)
- #5788, which lets a schedule trigger name its run-as principal (no OpenSpec change of its own)
- housekeeping-principals

## Usability

Where the path still costs the person time or surprises them:

- The hash spread surprises a person who expects an exact start time; the docs page shows how to read the next slot.
- UTC-only cron surprises a person in another time zone; the page gives an example.
- A refused save names the one hour minimum and the save command.
- A schedule that is refused pauses only after 5 slots, for a daily schedule after 5 days. The trigger shows the refused delivery from the first day.
- A save does not end a pause. The trigger shows the pause, and the docs page names the resume route.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Dispatcher.Scheduled exists as an interface method. (`pkg/trigger/ports.go:180`)
- trigger.Store is the store port. (`pkg/trigger/ports.go:23`)
- The trigger HTTP adapter holds the store. (`internal/api/triggers/triggers.go:59`)
- The durable scheduler starts one operation per tick. (`pkg/durable/scheduler_test.go:208`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 214: A user-facing feature needs its docs page in the same pull request** (not owner-tagged).

- Decisions that apply: 1 (current).
- Changed by: ADR 315 extends. Chain to the end: ADR 315.
- Current rule: this ADR, with ADR 315.
- Quote: "Docs in the same pull request. A pull request that adds or changes a feature that a person or a client can see adds or changes its page in the user documentation."
- Effect: The change adds the docs page for schedule triggers in the same pull request.
- Conflict: none.

**ADR 263: Drift detection is a plan-only refresh job with a drifted status and an opt-in schedule** (records decisions of the owner. Decisions 8 to 20 are of the product manager).

- Decisions that apply: 14 (current), 15 (current), 16 (current).
- Changed by: ADR 354 extends; ADR 358 extends decision 7; ADR 366 changes decision 12. Chain to the end: ADR 354, ADR 358, ADR 366.
- Current rule: this ADR, with ADR 354, 358, 366.
- Quote: "The schedule reuses the durable schedule of issue 909. One cron parser serves both."
- Quote: "The presets are `hourly`, `every-6-hours`, `daily` and `weekly`."
- Quote: "The schedule of a unit pauses after 5 failed checks in a row."
- Effect: The cron code gives the presets, UTC rule, minimum and spread that drift schedules use. A schedule trigger also pauses after 5, but only refused slots count.
- Conflict: none.

**ADR 267: Run triggers: three kinds, a plan only, started through the job service** (decisions 1 to 8 are decisions of the owner. Decisions 9 to 23 are of the product manager).

- Decisions that apply: 5 (current), 6 (current), 15 (current), 18 (current).
- Changed by: ADR 273, 299, 338, 369 and 370 change decision 14. ADR 299 changes decision 19. ADR 307 extends decision 8. ADR 310 changes decision 22. ADR 407 and ADR 413 change decision 9.
- Current rule: this ADR, with ADR 273, 299, 307, 310, 369, 370, 407, 413.
- Quote: "A schedule has a frequency from a list or a custom cron expression."
- Quote: "A schedule fires once per period across several instances. A schedule trigger uses the durable schedule (ADR 263 decision 14), so that of several instances one starts the job of a period."
- Effect: The change implements the frequency, one start per period, the schedule source kind and the one minute tick with one catch-up run.
- Conflict: none.

**ADR 369: The actor of a job** (owner).

- Decision that applies: 7.
- Changed by: ADR 370 changes. ADR 378 extends decision 1. Current rule: this ADR, with ADR 370, 378.
- Quote: "The run-as principal must be a service principal."
- Quote: "not with the grants of the last saver"
- Effect: The try and the commit check only the run-as principal. The entry holds the last saver as the configurer.
- Conflict: none.

**ADR 370: Housekeeping principals replace the namespace service principal** (owner).

- Decision that applies: 1.
- Changed by: ADR 394 changes decision 3. Current rule: this ADR, with ADR 394.
- Quote: "No automation of a person and no code path uses it."
- Effect: A schedule trigger with no run-as principal is refused. There is no fallback.
- Conflict: none.

**ADR 407: Namespace roles, a token policy, ephemeral units, previews, promotions and upgrade offers** (owner).

- Decision that applies: 5.
- Changed by: ADR 409 changes decision 8 and extends decisions 3, 5 and 9. ADR 412 extends decision 3. ADR 413 changes decision 6. Current rule: this ADR, with ADR 409, 412, 413.
- Quote: "A feature that needs the server to act needs a runner"
- Effect: A slot with no runner pool is refused with `runner.pool-required`, and the trigger shows it.
- Conflict: none.

**ADR 382: A repeatable domain refusal goes through the shared denial limiter** (owner).

- Decision that applies: 3.
- Changed by: -. Current rule: this ADR.
- Quote: "domain refusal that a caller can repeat records its audit entry through"
- Effect: A refused resume goes through the limiter. A refused slot has one entry, because no caller repeats it.
- Conflict: none.

**ADR 322: No migrations or compatibility code before the first tag** (decision 2 is of the owner).

- Decision that applies: 2.
- Changed by: ADR 325 changes decisions 1, 5 and 6. ADR 326 extends decision 1. ADR 362 changes decision 5. Current rule: this ADR, with ADR 325, 326, 362.
- Quote: "No migration or compatibility code for untagged shapes (owner)."
- Effect: The tables and columns go into the baseline of each dialect in place.
- Conflict: none.

**ADR 145: One notification model with sinks for email, chat and signed webhooks**.

- Decision that applies: 1.
- Changed by: ADR 424 (owner) changes decision 14: a filter names a unit by its stable ID. ADR 234 extends decision 1. ADR 210 changes route paths and action names. ADR 262 and ADR 315 add events and a pointer. The other changes in the index name other decisions.
- Quote: "type from one catalog, a scope (a namespace or `@server`), the object and"
- Effect: The new type `trigger.schedule-paused` is in the catalog and names the target unit by its stable ID.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- How does a cron expression map onto the durable schedule? ADR 267 decision 18: one durable schedule ticks each minute, the store keeps the next slot, and one catch-up run starts for the latest missed slot.
- Does a scheduled start skip gates and approvals? No. ADR 267 decisions 2 and 3: the start goes through the job service and all gates apply.
- How is the one hour minimum measured? As the smallest gap between two consecutive Next times; ADR 267 decision 5 sets the minimum interval of 1 hour.
- What happens to the next slot at a re-save? A save with another frequency computes it from the save time. Any other save keeps it. A save that changes the frequency, the run-as principal or enabled cancels the pending delivery with a record.
- Does the start need the grants of the last saver? No. ADR 369 decision 7 (owner): only those of the run-as principal.
- What counts toward the pause? A slot that a rule refused, one time. An outage does not count.
- Is the feature available in a namespace with no runner pool? No. Owner decision Q43-3 of 5 Dec 2026 (ADR 407): a feature that needs the server to act is not available without runners, and the API says why. The refusal uses the present code `runner.pool-required` (design.md, "Runner pool required").

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
