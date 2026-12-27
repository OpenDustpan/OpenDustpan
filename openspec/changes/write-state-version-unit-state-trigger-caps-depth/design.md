## Context

Follows triggers fan out from one source and chain from unit to unit. The store serializes trigger writes per namespace. The proposed dispatcher reads the stored chain, so a loop that no save made, for example in a restored backup, still stops. This part builds on the state write in publishUnitState and adds no observer.

## Decisions

1. **Caps and cycle check at save.** Inside trigger.Store.Put, in one serialized namespace transaction: read both caps from settings, count triggers of the unit and followers of the source, check the cycle, then write. Rows above a lowered cap stay. References use the stable unit ID.
2. **Two independent depth checks.** An automatic follows start records parent depth plus one in the plan job origin. A verified absence of an origin means zero for the parent. Check the limit before addition to prevent overflow. A manual fire retains the trigger ID and caller, sets depth to zero and skips the graph walk. Neither route starts an apply.
3. **Serialization on each adapter.** Each adapter serializes trigger writes of one namespace in a write transaction. The conformance suite runs the concurrent closing-save case on each adapter.

## Agent decisions for the proposed dispatcher

ADR 267 decisions 10, 15, 17 and 21 preserve ordered loop diagnostics, manual identity, runtime protection and namespace isolation. The pack sets the limit of 10. [GitHub Actions](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#workflow_run) limits workflow chains. [AWS Lambda](https://docs.aws.amazon.com/lambda/latest/dg/invocation-recursion.html) propagates invocation history through supported events. These precedents support a bounded chain with explicit provenance.

A job records the chain that actually ran, even if a trigger later changes. A plan alone publishes no state. The stored graph can block a short run because another enabled path is long. Keep this conservative protection for restored rows. Count the proposed edge once. Walk enabled predecessors by level through level 11, deduplicating full unit identities within each level. Retain edges for ordered cycle detection. A shared ancestor alone proves no cycle. Bound reads and memory separately from depth. Refuse on budget exhaustion and report only a proven cycle.

For [#1211](https://github.com/OpenDustpan/OpenDustpan/issues/1211), bind the latest committed final version to its source unit, namespace and producing job before using its origin. A verified workstation root may have no job. Failed reads, invalid counters and mismatched or missing expected jobs must never become roots. Retries reuse the original event and key. Check current service grants before protected reads. Revalidate authority, version, trigger identity and graph snapshot at admission to close races with revocation, replacement and restore.

Report one refusal even if both limits trip. Prefer a proven loop in traversal order, otherwise identify the failing depth and limit. Show paths only to readers authorized for every unit. Keep inaccessible names, IDs, dependency errors and origin metadata out of public errors and logs. A failed audit still leaves one safe log line and no start.

On main, `trigger.Applied` carries a unit and version. `finalVersions.LastFinal` returns a version ID. Neither supplies verified parent provenance. No production caller invokes `Dispatcher.Upstream`. The dispatcher and starter still deny automatic starts pending run-as support (ADRs 369 and 370). The shared dispatcher cases exercise this boundary and manual identity only.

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
