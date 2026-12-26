## Context

The e2e suite must drive each runner management route and each runner protocol step with a pinned real runner and a local launcher, with no mock runner and no retry that hides a failure.

## Decisions

1. **One real-runner flow covers all runner behavior.** One e2e flow creates a pool, mints a join token, joins a pinned real runner, runs a plan and an apply, cancels one job, drains and retires the runner, checks each route answer, each refusal, each action refusal, the Idempotency-Key replay on drain and retire, the claim expiry after a crash, the drain race rule and the cleanup, on SQLite and on PostgreSQL over TLS against the real binary.
2. **No retry mask in the e2e flow.** The flow uses the sandboxed process of the machine coordinator and the local launcher only, records each attempt, and fails when a step needs a retry to pass. Retain the retired runner record for audit. Clean up the isolated test resources after the checks. If the store is down, fail and report the leftover IDs.

## ADR check

- ADR 133 decisions 2 (owner), 3 and 8 still apply with ADRs 204, 350 and 386. "The retire expires its claims in the same transaction, and the takeover rules apply." Drain lets current work finish. Retirement ends access immediately. A crash tests lease expiry separately.
- ADR 138 decision 4 (owner) still governs audit after the route changes in ADR 210. "Each of these writes one audit entry in the transaction of the change (`runner.AuditRules`):" Check the principal, namespace, pool object and runner ID on the `runner-retired` change (`internal/api/runnerpools/admin.go:160,719`).
- ADR 210 decision 6 (owner) still applies with ADRs 247 and 286. "Each route of the tool-neutral API that changes data (`POST`, `PUT`, `PATCH`, `DELETE`) accepts the header `Idempotency-Key`." Two 204 responses to retire can result from an unchanged row. Task 2.1a remains open for stored replay.

## Structure

The flow uses the management routes in `internal/api/runnerpools/routes.go` and the signed protocol in `internal/api/runnerapi/routes.go`. It adds no route, stored reference or guard.

## Risks

- The pinned runner artifact can drift from the server and break the suite.
- A failed flow can leave a runner or a pool that blocks later runs.

## Diagrams

After this change:

```mermaid
sequenceDiagram
operator->>server: create pool
server->>operator: pool id
operator->>server: mint join token
runner->>server: join with token
runner->>server: poll and claim job
runner->>server: report job
operator->>server: cancel job
operator->>server: drain runner
operator->>server: retire runner
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[internal/api/runnerapi]
```

New imports of this change (each one allowed by the module rules):

- `e2e` imports `internal/api/runnerapi`

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> created
created --> joined
joined --> claimed
claimed --> reported
claimed --> retired : expire claims
reported --> drained
drained --> retired
retired --> [*]
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| reliability | 100 | percent pass on a clean installation | e2e real-runner flow on SQLite and PostgreSQL over TLS |
| maintainability | 0 | leftover pools or runners after a failed run | e2e real-runner flow teardown |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph ext[Untrusted: operator workstation, runner host]
A[operator CLI] --> B[pinned runner]
end
subgraph b1[Boundary: TLS and auth at API]
C[runner-pools API] --> D[runner protocol]
end
subgraph b2[Boundary: server trust]
E[job service] --> F[store]
end
A --> C
B --> D
C --> E
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| TLS and auth at API | S | A caller spoofs another team and lists pools or joins a pool with a guessed token. | authorize at point of use | Require TLS and an access token with the pool read or manage action; join needs a one-use join token. | Send a pool list with no token and a join with a revoked token; both fail closed. |
| TLS and auth at API | S | A caller spoofs another team and lists pools or joins a pool with a guessed token. | boundary check | Allow-list pool and token fields and reject unknown values without repair. | Send overlong names and bad token shapes; server answers 400 and stores nothing. |
| TLS and auth at API | S | A caller uses an old token or runner key. | limit | Bind the token to one pool and one use. End access at retirement. | Expect 401 `token-used` on reuse and 403 `retired` on a later signed heartbeat. |
| TLS and auth at API | S | A caller spoofs another team and lists pools or joins a pool with a guessed token. | encode or contain | Store only hashes of join tokens and runner keys; never log a secret. | Dump logs and rows after a join; no secret value shows. |
| TLS and auth at API | S | A caller spoofs another team and lists pools or joins a pool with a guessed token. | fail closed | Deny on store or auth error and write an audit entry. | Break the store call in a test double; call denies and audit holds the denial. |
| server trust | T | A runner tampers with a job report to claim or overwrite the work of another runner. | authorize at point of use | Check the fence and the claim owner at each report and state write. | Send a report for a job owned by another runner; server refuses. |
| server trust | T | A runner tampers with a job report to claim or overwrite the work of another runner. | boundary check | Validate job IDs, sequence numbers and log sizes at the protocol boundary. | Send a huge log chunk and a bad job ID; server rejects both. |
| server trust | T | A runner tampers with a job report to claim or overwrite the work of another runner. | limit | Expire claims at lease end and cap log size per step. | Kill a runner mid-job; claim expires and a second runner takes the job once. |
| server trust | T | A runner tampers with a job report to claim or overwrite the work of another runner. | encode or contain | Run steps in the sandboxed process launcher only, never in the server. | Run a step that reads server files; sandbox denies the read. |
| server trust | T | A runner tampers with a job report to claim or overwrite the work of another runner. | fail closed | Fail the job on launcher or store error and keep the audit trail. | Fail the report write; job marks failed and the audit keeps the attempt. |

## Contracts

**runner-pool**

- Invariant: Pool members are stable IDs of runners, never names alone.
- Invariant: A retired runner has no live claim or valid job session. Its record stays for audit.
- `join-with-token`: A valid signed join needs an unused, unrevoked token for the pool. Consume it once.
- `drain-retire`: Require `namespace:manage-runners`. Drain stops new claims. Retire returns 204 with or without a live claim. Commit retirement, claim expiry and one audit change together.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Real runner plan and apply | Runner process is killed during a job. | Wait for claim lease expiry, then let a second runner claim the same job once. | First claim expires; job returns to queued then runs on the second runner. |
| Cancel drain retire | Drain arrives while a claim starts. | Keep the in-flight claim; refuse new claims on the drained runner with no retry. | Open claim finishes; drained runner stays idle. |
| Runner join | Token was used or revoked. | Use a fresh token. | 401 `token-used`. No runner added. |
| Runner join | Token is unknown. | Check the token source. | 404 `not-found`. No runner added. |
