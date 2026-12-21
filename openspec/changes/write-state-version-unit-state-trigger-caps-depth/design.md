## Context

Follows triggers fan out from one source and chain from unit to unit. The store serializes trigger writes per namespace. The dispatcher reads the stored chain, so a loop that no save made, for example in a restored backup, still stops. This part builds on the state write in publishUnitState and adds no observer.

## Decisions

1. **Caps and cycle check at save.** Inside trigger.Store.Put, in one serialized namespace transaction: read both caps from settings, count triggers of the unit and followers of the source, check the cycle, then write. Rows above a lowered cap stay. References use the stable unit ID.
2. **Depth guard over the stored rows.** Before an automatic start, the dispatcher walks the enabled follows triggers above the source, level by level, with each unit at most once in a level. It refuses a cycle and a chain deeper than 10, writes one audit entry and one log line, and keeps the refusal if the audit write or the read fails. A job carries no depth: a trigger starts plans only, so a count in the job never goes above 1. A manual fire does not walk the chain.
3. **Serialization on each adapter.** Each adapter serializes trigger writes of one namespace in a write transaction. The conformance suite runs the concurrent closing-save case on each adapter.

## Structure

Unexported capped trigger writer made only by its constructor; only Put writes a trigger, and Put reads caps from settings, holds the namespace transaction, then checks caps and cycle before the write.

## Risks

- A concurrent save skips the cycle check when an adapter does not serialize.
- A changed cap does not apply when an old value is cached.

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant A as trigger save
participant P as trigger.Store.Put
participant D as dispatcher
A->>P: read caps, count, cycle walk
P-->>A: write, 422 for a limit or 409 for a loop
D->>D: read the stored chain
D-->>A: start plan or refuse above 10
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| depth refusal fan-out | 0 | plans started past depth 10 | one trigger chain deeper than 10 |

## Threat model

Data flow and trust boundaries:

```mermaid
Namespace administrator saves a follows trigger via REST API -> trigger store; dispatcher starts plan jobs after it reads the stored chain.
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| namespace | D | One source or one loop starts an unbounded number of plans and blocks runners. | limit | Caps and cycle check inside the serialized Put transaction. | Two concurrent closing saves of one namespace; one is refused with the loop path. |
| namespace | D | One source or one loop starts an unbounded number of plans and blocks runners. | fail closed | The dispatcher refuses a stored cycle and a chain deeper than 10, with an audit entry. | Store a loop past the save check; the dispatcher starts nothing. |

## Contracts

**trigger**

- Invariant: A follows trigger names one source unit by stable unit ID in the same namespace.
- Invariant: Trigger count of one unit stays at or below the per-unit cap after each save.
- Invariant: Follower count of one source stays at or below the per-source cap after each save.
- `Put`: pre: Caller holds unit:manage on the unit.; Caps are read from settings inside the call.. Post: Refuses above either cap with trigger.invalid and the cap number.; Refuses a cycle with trigger.cycle and the loop path in order..

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Trigger save checks caps and cycle. | Store fails inside the serialized write. | Return the store error with no retry. | No trigger row is written. |
| Dispatcher refuses a chain deeper than 10. | Audit write fails. | No retry from the source apply. | The start stays refused with one log line and no new plan. |
