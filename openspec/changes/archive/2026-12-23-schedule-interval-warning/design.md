## Context

Each process ensures each of its schedules once after its start. The worker component does it after a random delay of 60 s at most. A process with only the `api` component does it before it serves.

## Decisions

1. **The store writes the entry.** `pkg/audit` imports `pkg/durable`, so the port cannot name an audit entry. The port takes the instance ID and says that the store writes the entry. `audit.ScheduleIntervalEntry` builds it for each adapter. A caller cannot forget it.

2. **One function for both callers.** `durable.Ensure` calls the store and logs the warning after the commit. `durable.NewScheduler` refuses a configuration without an instance ID.

3. **The locks on PostgreSQL.** The transaction takes the lock of the audit scope `@server` first, as the capability `audit-chain` requires. It then inserts the row, or locks the row that exists with `FOR UPDATE`. The first lock orders two starts of this version. The row lock also orders the start of an older binary, which does not take the first lock. On SQLite, the write lock of the transaction orders both.

4. **Compare what the row holds.** The stores compare whole milliseconds, so a rounded interval does not warn at each start.

5. **Its own action.** The entry has the action `server:change-schedule-interval`, the kind `change` and the channel `startup`. The subject is the instance ID and the object is the name of the schedule. No grant holds this action, because no caller asks for it.

## Contract

- Log, level WARN: `this start changed the interval of a schedule for all instances`, with `schedule`, `old_interval`, `new_interval` and `instance_id`.
- Audit entry: one change with the key `interval`, `old` and `new`, for example `1h0m0s`.
- SDK: `EnsureSchedule(ctx, spec, by)` answers `EnsuredSchedule`. `SchedulerConfig` gets `Owner`. A store outside this repository must follow.

## Risks

- Each start takes the `@server` lock once for each schedule, for a short transaction. A start with the stored interval writes no entry.
