## Context

Several `opendustpan serve` instances share one PostgreSQL database. Restore swap must not hold locks for DROP, audit sinks must not drift per process, and readiness must reflect chain gate.

## Decisions

1. **The cleanup step drops the old data.** The cleanup step runs after the swap. It derives the name of the old schema from the restore ID and drops it with `SET LOCAL lock_timeout` of 5000 ms. A held lock is a wait: the step ends with no failure and runs again after a wait. The restore row counts the waits. The tenth wait ends the restore `failed` with `ErrCleanupDeferralLimit`, and the restored data stays live. A second run changes nothing. There is no state `dropping` and no stored schema name: a derived name with a pattern check has no input that can be wrong.
2. **Shared cursor lag and readiness gate.** Read sink lag from shared cursor row on database clock, not process memory. The bound is 300 s. The settings show it as `audit-sink-max-lag-seconds` and the capabilities as `auditSinkMaxLagSeconds`. Readiness debounces 30 s before leaving not ready. Chain gate invalid marks not ready.
3. **No retry in the server.** A state upload that meets an unavailable store returns the error after one attempt. The client sends it again. An unknown commit outcome gives no proof of a rollback, so the server keeps the blob.

## Structure

`CleanRestoreAreas` of the store port drops the staging areas and the old schema of the restore under the fence of the step, in one transaction. `dropCleanSchemas` checks each name against a pattern before its drop. A refused name rolls back the transaction, so no schema goes.

The store port `RestoreOperations.DeferRestoreCleanup(ctx, fence, id, wait, entries []audit.Entry)` counts one wait. It adds no new exported type: the port is not part of the SDK surface, and a new argument struct would be new SDK surface. `entries` holds exactly two audit entries: `entries[0]` goes to the audit log at the first wait and `entries[1]` at the wait that reaches `MaxCleanupDeferrals`. The limit is the constant `MaxCleanupDeferrals` (10) in each store, not an argument, because no caller needs another limit. `ValidateCleanupDeferral(id, wait, entries)` checks the ID, the reason text and the count of entries at each store, and each store checks the content of both audit entries. The count, its cap, the reason and the audit entries are written in one store transaction under the fence.

## Risks

- Lock wait blocks worker slot during contention
- Readiness flap when chain check runs long

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant W as pkg/backup
participant S as internal/store/postgres
participant H as pkg/dustpan
W->>S: claim the cleanup step with a fence token
W->>S: SET LOCAL lock_timeout then DROP SCHEMA old live
S-->>W: done, or a counted wait after a lock timeout
H->>S: read shared sink cursor and chain gate
S-->>H: lag seconds and gate verdict
```

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> swapped
swapped --> waiting: a lock holds the old schema
waiting --> waiting: at most 10 waits
waiting --> cleaned
swapped --> cleaned
cleaned --> [*]: succeeded
waiting --> [*]: failed at the tenth wait
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| none affected | No new latency budget; drop step bounded by lock_timeout and retry |  |  |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph client_boundary[client boundary]
C[console browser]
end
subgraph server_boundary[server boundary]
H[handler]
S[service]
D[(database)]
end
C-->H
H-->S
S-->D
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| client boundary | S | Spoofed readiness reason hides lag or chain failure | boundary check | Allowlist of readiness reasons `sink-lag` and `chain-gate` at boundary; unknown reason fails closed | Send forged readiness reason direct to console path, expect refusal |
| client boundary | S | Spoofed readiness reason hides lag or chain failure | encode or contain | Encode reason text with no input echo in 503 shape | Send reason with CR LF direct to handler, expect no header split |
| client boundary | S | Spoofed readiness reason hides lag or chain failure | limit | 30 s debounce on leaving not ready bounds flap | Flap lag across bound each second, expect stable not ready |
| client boundary | S | Spoofed readiness reason hides lag or chain failure | authorize at point of use | Readiness checks chain gate at point of use before answering ready | Mark chain invalid then query readiness, expect not ready |
| client boundary | S | Spoofed readiness reason hides lag or chain failure | fail closed | Any chain read error answers not ready, with a log entry for each change of the reason | Drop database mid-read, expect not ready and no ready answer |
| server boundary | T | Wrong-schema DROP or replayed stale fence deletes live data | boundary check | Allowlist pattern for the derived schema name | `TestDropCleanSchemasRefusesWrongSchema`: another name is refused with no DROP |
| server boundary | T | Wrong-schema DROP or replayed stale fence deletes live data | encode or contain | Quoted identifiers and placeholders with no string-built SQL | Send schema name with quote and semicolon direct to store, expect no execution |
| server boundary | T | Wrong-schema DROP or replayed stale fence deletes live data | limit | 5000 ms lock_timeout and 10 deferred tries per restore | Hold the lock through 10 waits, expect `failed` with `ErrCleanupDeferralLimit`, the swap in place and an audit entry |
| server boundary | T | Wrong-schema DROP or replayed stale fence deletes live data | authorize at point of use | Fence token check on drop step and audit chain gate check at point of use | Replay stale fence token, expect refusal; forge invalid chain, expect not ready |
| server boundary | T | Wrong-schema DROP or replayed stale fence deletes live data | fail closed | Stale fence and database gap fail closed | Drop database mid-step, expect not ready and no half DROP |

## Contracts

**restore**

- Invariant: Control tables never enter swap
- Invariant: Each fenced step is idempotent
- `CleanRestoreAreas`: pre: the swap committed. Post: the old schema is absent, or the step counts one wait.
- `RestoreSteps`: pre: Restore row exists. Post: The step list holds the cleanup step after the swap step.
- The finalize of a state upload: pre: the content is in the blob store. Post: one finalize transaction ran. The server does not send it again.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| cleanup | Lock timeout on DROP | Count the wait and run the step again after a wait. The tenth wait ends the restore with an audit entry. The swap stays | applying, then succeeded or failed |
| cleanup | Worker killed mid-drop | The next worker claims the operation after the lease ends and runs the step again | applying |
| readiness-gate | Database gap during sink read | Fail closed to not ready, retry on next tick | not-ready |

## Change impact (computed from main)

Tests:

- `pkg/dustpan/audit_required_test.go` names `checkAuditStores`
