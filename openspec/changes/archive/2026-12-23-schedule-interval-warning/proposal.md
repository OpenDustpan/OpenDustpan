---
version: 1
---

Issue: #670 (item M18).

## Why

Persona: operator who runs two or more `opendustpan serve` processes on one PostgreSQL database, or who updates a server.

Each start writes the interval of its binary to the row of each job schedule. The last start wins for all instances. When two versions, or two programs that embed the server, have different intervals, a start changes how often a job runs on the whole installation. Nothing shows this change.

The path after this change:

1. **Log.** The start that changes an interval logs one warning with the schedule, the old interval, the new interval and the instance ID.
2. **Audit log.** The installation log (`@server`) gets one entry with the same facts and the reason. `GET /api/audit/entries?organization=@server` lists it.
3. **Guide.** `docs/guides/several-instances.md` says what the warning means and what to do.

| What the person may hit | What helps |
| --- | --- |
| One warning for a schedule after an update. | Nothing to do: the new version has another interval. |
| The warning comes back with the two intervals swapped. | An instance of the other version started again. Finish the update. |

## Evidence

- `EnsureSchedule` in `internal/store/postgres/durable_schedules.go` and `internal/store/sqlite/durable_schedules.go` reads the row and then always writes the interval of the caller. It answers only the new state.
- The PostgreSQL adapter reads the row without a lock, so two starts at the same time could both see the old interval.
- `step` in `pkg/durable/scheduler.go` and `startBackground` in `pkg/dustpan/dustpan.go` drop the result.

## Fix boundary

- `durable.ScheduleStore.EnsureSchedule` takes the instance ID and answers the interval that it replaced.
- The store writes the audit entry in the transaction that changes the interval.
- Both callers use one function that logs the warning.

Out of scope:

- Which interval wins. The last start still wins.
- A setting for an interval.
- A new table or column.

## ADR check

**ADR 72: Scale out on one database with durable operations.** The owner decided it. Current rule: "this ADR, with ADR 73, 75, 103, 126, 151, 166, 240, 249, 280, 298".

- Decision 3: "A schedule is a row." Effect: no conflict. The row keeps its shape and its meaning.
- Decision 2: "There is no instance registry." Effect: no conflict. A start compares its interval with the row, not with another instance.

**ADR 63: Installation settings.** Decision 10 gives the entry of each start. Effect: no conflict. This entry has its own action, so a reader does not take it for the start entry.

## Open questions

Open questions: none.

Considered and answered:

- Is a log line enough? No. The change is automatic and affects all instances. The project rule asks for a record of who did it and why.
- Can a stopped process lose the entry? No. The entry and the change are one transaction.
- Can the entry stop a start? If the store cannot write the entry, the interval does not change. The worker tries again. A process with only the `api` component does not start, as before for a failed write of a schedule.

An adversarial second pass by a model of another provider was not done, because none is available in this environment.
