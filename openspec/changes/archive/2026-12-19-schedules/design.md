## Context

Three instances share one PostgreSQL database on one installation. Each job schedule present on main is a row with next_run_at. The test shortens each interval to 10 s in its own database and counts durable_operations start keys for 60 s.

## Decisions

1. **Keep the existing claim.** The conditional UPDATE of ADR 72 decision 3 stays the only schedule claim path. There is no leader election and no instance registry.
2. **Test-only interval.** A database trigger on `durable_schedules`, that the e2e step makes in its own test database, sets the 10 s interval (`e2e/ha_schedules_test.go`, `haFastSchedules`). The binary has no code path, flag, setting or environment variable for it, so a production build cannot use it. This replaces the test-only constructor of the first draft: main shipped the database trigger, and it keeps the interval out of the binary.
3. **Lease on the operation.** The 30 s lease and the fencing token sit on the tick durable operation per ADR 72 decision 2. The schedule row has no expiry. A holder death hands the operation over after expiry, and the next due tick collapses missed slots into one run.

## Structure

No new type. The test-only interval lives in the test database only. No new tool and no new analyzer.

## Risks

- A crash between schedule claim and tick insert skips that slot. The step proves at-most-once, not zero loss.
- Clock skew between instances cannot cause a double claim because the claim uses the database clock in one conditional UPDATE.

## Diagrams

States and transitions after this change:

```mermaid
stateDiagram-v2
  due --> claimed : ClaimDue wins UPDATE
  claimed --> running : insert tick operation
  running --> succeeded : complete with fencing token
  running --> pending : expiry then takeover
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| none affected | Exit test only with no production latency change. |  |  |

## Contracts

**durable schedule**

- Invariant: At most one instance wins a due tick.
- Invariant: Start keys hold no instance ID.
- Invariant: The tick operation carries the expiry and the fencing token.
- `ClaimDue`: pre: The caller gives the database clock.. Post: next_run_at moves forward by one interval on the database clock.; The tick operation starts with one start key and a 30 s lease..

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| claim tick | Instance dies after the schedule claim and before the tick insert. | No retry of that slot. The next due tick runs once. | pending for the next interval |
| run tick | Holder of the tick operation dies mid-run. | Another instance claims after the 30 s expiry with a higher fencing token. A stale write with the old token fails. | running on the new holder |
| claim tick | Instance clocks differ. | No retry needed. The claim uses the database clock. | due once |
| renew lease | Database gap outlasts the 30 s lease. | Renewals fail, the operation expires, and another instance claims after the gap. | pending then running |
| claim tick | Database is down at the claim moment. | The claim fails with 503 and Retry-After. The tick stays due. | due |
