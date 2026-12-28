---
version: 7
---

Issue: #1211.

## Why

**Persona: developer.** A Developer keeps unit B in sync with unit A. The Developer sets a follows trigger on B, applies A, and expects one plan of B for each applied version that is still current, with no extra runs and no silent skip.

The user path this change must make work:

1. **API.** Create a follows trigger on unit B with source unit A and when applied, through the trigger routes.
2. **CLI.** Apply unit A with the real OpenTofu CLI from a workstation or through a job.
3. **API.** Watch the plan job of unit B start once for the new final version and read the live log.
4. **Docs page.** Read the docs page that names which runs count as an apply and whose grants govern a read.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Fire of a version that is not the last final version of the source. | 409 `trigger.version-mismatch`. Read the trigger to see the newest version. | `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}` |
| A rule refuses the plan of one follower, for example a policy or a missing pool. | The trigger shows `refused` and the reason code. The other followers continue. Remove the reason, then fire the version. | `POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}/fire` |
| An outage or a full job limit stops the plan. | The trigger shows `pending` and the time of the next try, or `expired` after 24 hours. Then fire the version. | `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}` |
| A plan that a person fired reads a source output, and the caller or the last saver lacks the grant. | The server denies the read and writes an audit entry. Ask a namespace administrator to change the grants. | `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` |
| A fire fails with 409 `runner.pool-required`. | The namespace has no runner pool for jobs, so no follows trigger can start a plan. Make a pool, then fire again. | `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools` |

Evidence for the claims above:

- The trigger dispatcher port and its conformance harness already exist. Proof: pkg/trigger/ports.go:193:// Outcome is the result of one trigger in a Dispatcher.Upstream call. and pkg/trigger/triggertest/dispatcher.go:92:out, err := h.Dispatcher.Upstream(t.Context(), trigger.Applied{Unit: a, Version: applied})
- The version-mismatch sentinel already exists. Proof: pkg/trigger/trigger.go:48 and pkg/trigger/dispatcher.go:235:return ErrVersionMismatch
- Trigger rows already carry the last saver subject and stable principal ID. Proof: pkg/trigger/trigger.go:188:LastSaver string and pkg/trigger/trigger.go:190:LastSaverID string

## What Changes

- The transaction that makes an OpenTofu version final also stores one delivery for each enabled follower. Pulumi sends nothing in this slice.
- A worker starts one plan for each delivery. The job, its audit entry and the outcome commit together. A rule ends the delivery. An outage or a full job limit gets more tries for at most 24 hours.
- The trigger read route shows the newest delivery. A save that cancels a delivery says so.
- One notification for each trigger and outage, through the present subscriptions.
- A restore cancels pending deliveries and starts no follower for a restored version.
- The job carries the trigger ID. Each read of a source output checks the current grants of the caller and the last saver for a plan that a person fired, and only those of the run-as principal for an automatic plan. It denies when a principal is missing, deleted or disabled. The server refuses the read of another unit by an automatic plan unless a delivery proves that the worker started the job.
- Follows triggers publish a declared dependency edge for the graph and safe delete.
- The trigger fire route takes an optional version, and starts the plan of that trigger for a version that it missed.
- A docs page names which runs count as an apply.

Out of scope:

- Run-time follower caps and run-time depth stop
- The when value outputs-changed and its changed-outputs filter
- Pulumi update sender
- Schedule and review-request-push triggers
- A metric of waiting deliveries. ADR 32 decision 5 leaves such gauges to a later ADR.
- An automatic replay of a refused, canceled, superseded or expired version

Depends on:

- write-state-version-unit-state-1
- job-service-unit-settings-pool
- output-sharing
- `write-state-version-unit-state-1` (the part before it in the split)

## Usability

Where the path still costs the person time or surprises them:

- A Developer who expects a plan after every run is surprised that a plan with no state change starts nothing; the docs page says only a final state version counts.
- A plan that a rule refused does not start when the reason is gone. The trigger shows the code, for example `runner.pool-required`, and the person fires the version.
- A change freeze does not stop the plan of a follower, because a plan changes nothing.
- A refire needs the version ID. The trigger read route shows it to a caller that can read the source.
- After a restore, the followers wait for the next apply or for a fire by hand. The page on restores says so.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Dispatcher.Upstream is the fan-out entry point. (`pkg/trigger/ports.go:245`)
- ErrVersionMismatch reports an event that is not a final state version of the unit. (`pkg/trigger/trigger.go:48`)
- Trigger rows carry LastSaver and LastSaverID. (`pkg/trigger/trigger.go:190`)
- A test of the final-version read path exists. (`pkg/dustpan/triggers_versions_internal_test.go:36`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 267: Run triggers: three kinds, a plan only, started through the job service** (decisions 1 to 8 are decisions of the owner. Decisions 9 to 23 are of the product manager).

- Decisions that apply: 2, 3, 4 and 7 (owner, current), 9 (changed), 11, 12, 13 and 15 (current), 14 (changed), 20 and 21 (current).
- Changed by: ADR 273, 299, 338, 369 and 370 change decision 14. ADR 299 changes decision 19. ADR 307 extends decision 8. ADR 310 changes decision 22. ADR 407 and ADR 413 change decision 9.
- Current rule: this ADR, with ADR 273, 299, 307, 310, 369, 370, 407, 413.
- Quote: "The gates, the approval rules, the change freezes, the manual locks and the limits of open jobs apply to the job as to any job."
- Quote: "For OpenTofu over the state backend, any final state version counts."
- Quote: "A trigger starts a plan and nothing else. The acceptance criteria name a plan for each kind."
- Effect: The delivery starts a plan through the job service. A change freeze does not refuse a plan, as for any plan job. A full job limit holds it back until open jobs end. Nothing crosses a namespace.
- Conflict: none.

**ADR 369: The actor of a job** (owner).

- Decision that applies: 7.
- Changed by: ADR 370 changes. ADR 378 extends decision 1. Current rule: this ADR, with ADR 370, 378.
- Quote: "The run-as principal must be a service principal."
- Quote: "The audit entry names the run-as principal as the actor, the automation and its trigger. The person who configured the automation is recorded as the configurer."
- Effect: The try, the commit and each read use the run-as principal. The last saver gives no right to an automatic plan. The entry holds the stable ID of the last saver as the configurer. A damaged delivery row gives the entry of its trigger the same names. The entry says `system` only when no valid trigger can be read, because then no run-as principal is known.
- Conflict: none.

**ADR 370: Housekeeping principals replace the namespace service principal** (owner).

- Decision that applies: 1.
- Changed by: ADR 394 changes decision 3. Current rule: this ADR, with ADR 394.
- Quote: "No automation of a person and no code path uses it."
- Effect: There is no fallback to a namespace service. The delivery adds no housekeeping task: the state write, the save, the restore or the try ends a row.
- Conflict: none.

**ADR 362: Stable IDs** (owner).

- Decision that applies: 1.
- Changed by: ADR 363 extends decision 2. ADR 424 and ADR 435 extend decision 1. Current rule: this ADR, with ADR 363, 424, 435.
- Quote: "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it."
- Effect: The row and the restore rule use the IDs of the trigger, the units, the principal and the version.
- Conflict: none.

**ADR 250 and ADR 382: Defense in depth, and the denial limiter** (ADR 382 is owner).

- Decisions that apply: ADR 250 decisions 1 to 5, ADR 382 decisions 1 and 3.
- Changed by: ADR 382 extends ADR 250 decision 3. ADR 396 extends ADR 250 decision 5. Current rule: ADR 250, with ADR 382, 396.
- Quote: "Every denial and every use of a privilege goes to the audit log."
- Quote: "A new domain refusal that a caller can repeat records its audit entry through the shared denial limiter."
- Effect: A refused fire by hand goes through the limiter. An automatic refusal has one entry for each delivery: no caller repeats it, a delivery ends one time, and the entry names the trigger and the version, or says that it could not read them. A try with no valid receipt goes through the limiter, because a fault can repeat it. A follower that a publication skips has no delivery. A person who writes state can repeat that skip, so its entry goes through the limiter too, and the count stays in the database. The limiter would join the entries of the followers that share a run-as principal.
- Conflict: none.

**ADR 407: A feature that needs the server to act needs a runner** (owner).

- Decision that applies: 5.
- Changed by: ADR 409 extends decision 5. Current rule: this ADR, with ADR 409, 412, 413.
- Quote: "Without a runner, the feature is unavailable. The API says why"
- Effect: A missing pool is a rule and not an outage. The delivery ends with `runner.pool-required`.
- Conflict: none.

**ADR 145, 149 and 424: Notifications** (ADR 145 is not owner-tagged for the decisions below. ADR 424 is owner).

- Decisions that apply: ADR 145 decisions 5, 7, 8 and 15, ADR 149 decisions 8 and 14, ADR 424 decision 1.
- Changed by: ADR 149 changes ADR 145 decision 15. ADR 424 changes ADR 145 decision 14. Current rule: ADR 145, with ADR 146, 149, 197, 203, 204, 210, 234, 241, 248, 262, 315, 334, 424.
- Quote: "A new type is a change of the catalog and of the reference documentation."
- Quote: "The store of each domain appends the notifications of a change in the transaction of the change"
- Effect: One new type, `trigger.delivery-delayed`. Its object is the target unit by its stable ID. The reader checks one more unit.
- Conflict: none.

**ADR 32: Observing the server** (not owner-tagged).

- Decision that applies: 5.
- Changed by: ADR 34, ADR 60 and ADR 210. Current rule: this ADR, with ADR 34, 60, 210.
- Quote: "Store and blob counters, and lock and lease gauges, wait for a later ADR."
- Effect: This change adds no metric.
- Conflict: none.

**ADR 273: Output sharing: the read-outputs action and sharing rules on the producer** (not owner-tagged).

- Decisions that apply: 5 (changed).
- Changed by: ADR 286 changes. ADR 391 changes decision 3. ADR 393 changes decision 5 and supersedes decision 3. ADR 451 changes decision 5 (owner, 2026-12-22).
- Current rule: this ADR, with ADR 286, 391, 393, 451.
- Quote: "Check 2: the principal that started the job holds `unit:read-outputs` on the producer with its own current grants, and `unit:read-secrets` for a secret output."
- Effect: The read uses the caller and the last saver, or the run-as principal for an automatic plan, with unit:read-outputs and unit:read-secrets, fail closed. The job comes from the job token or, for an open through a job session, from the live claim (ADR 451 decision 1). The proof of the start uses that job.
- Conflict: none.

**ADR 214: A user-facing feature needs its docs page in the same pull request** (not owner-tagged).

- Decisions that apply: 1 (current), 2 (current).
- Changed by: ADR 315 extends. Chain to the end: ADR 315.
- Current rule: this ADR, with ADR 315.
- Quote: "No page, not done. A reviewer refuses such a pull request when the page is not in it."
- Effect: The docs page ships in the same pull request.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- What counts as an apply? ADR 267 decision 12: for OpenTofu any final state version counts.
- When does a follows trigger fire? ADR 267 decision 13: when applied by default; outputs-changed is out of scope.
- Whose grants govern source output reads? ADR 273 decision 5 and ADR 267 decision 14: the last saver, checked at each read. ADR 369 decision 7 changes this for an automatic plan: the run-as principal.
- How does a delivery survive a crash? It commits with the state version, and its outcome commits with the job or with the audit entry of the refusal.
- What gets another try? Only an outage or a full job limit, for at most 24 hours. design.md, "Results of one try", lists each result.
- Does a version start again on its own after a refusal, a cancel or the maximum age? No. A person fires it.
- Which save cancels a delivery? One that changes the source, the run-as principal or enabled.
- What does a restore do? It cancels pending deliveries, and a restored version starts no follower on its own.
- Who gets the notification of an outage? The present subscriptions, one for each trigger and outage, for a reader of both units.
- How long does a delivery row stay? As long as its job. A row without a job stays for 30 days, and the newest one of a trigger always stays.
- Does a follows trigger cross namespaces? ADR 267 decision 21: no.
- Is the feature available in a namespace with no runner pool? No. Owner decision Q43-3 of 5 Dec 2026 (ADR 407): a feature that needs the server to act is not available without runners, and the API says why. The refusal uses the NEW code `runner.pool-required` (design.md, "Runner pool required").

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
