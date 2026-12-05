## Context

Write-back is the executor that commits API config edits to the git host. It runs in the server on the durable runner, uses the Forge port, and the team CI applies the change.

## Decisions

1. **Base-commit write-back with job trailer and head scan.** The write-back deliver phase reads each edited file at the base commit, applies only the keys of the edits, creates a missing editable file, checks the base is still the branch head at commit time, writes one direct-push commit with the trailer Dustpan-Job holding the job ID under the server forge identity, and refuses edits outside the editable config files of the tool StepPlanner. Idempotence keys on the job ID: before pushing, the deliver phase reads the branch head and scans at most 20 head commits for the trailer Dustpan-Job holding the job ID; on a match it records that commit and pushes nothing.

## Structure

An unexported writeBackApplier built only by NewWriteBackApplier, which holds the base commit, the checked edits, and the job trailer. No other constructor can make it.

## Risks

- A commit with a wrong base overwrites a team push.
- A forge secret reaches the job log.

## Diagrams

After this change:

```mermaid
sequenceDiagram
Developer->>API: edit config value
API->>Job: start write-back job
Job->>Forge: read base, commit with Dustpan-Job trailer
Forge->>CI: team CI applies after merge
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/forge]
P2[pkg/forge/forgetest]
P2 --> P1
```

States on main in the touched packages:

```mermaid
stateDiagram-v2
added
modified
deleted
renamed
pending
success
failure
error
open
merged
closed
unknown
```

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> queued
queued --> running
running --> succeeded
running --> failed
running --> expired
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| deliver retry bound | 5 | attempts | one write-back deliver phase |
| job expiry | 14 | days | one write-back job with no final state version |
| commit count | 1 | commits | one write-back job including retries |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph B1[Client to server boundary]
C[Developer] --> API[Tool-neutral API]
end
subgraph B2[Server to forge boundary]
API --> WB[Write-back deliver]
WB --> F[Forge]
end
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Client to server boundary | T | A caller edits a file outside the unit config or reads a secret from the job log. | authorize at point of use | Handler checks unit write grant and writes denial to audit log. | Edit without grant gets 403 and an audit entry. |
| Client to server boundary | T | A caller edits a file outside the unit config or reads a secret from the job log. | boundary check | Service refuses paths outside editable config files and outside the code location before any forge call. | Edit with dot-dot path is refused with no forge call. |
| Client to server boundary | T | A caller edits a file outside the unit config or reads a secret from the job log. | encode or contain | Job log writer strips secret values and writes only the error class. | Forge error with secret leaves no secret in the job log. |
| Client to server boundary | T | A caller edits a file outside the unit config or reads a secret from the job log. | limit | ValidateEdits caps edit count and value size before the forge call. | Oversize edit batch is refused with no forge call. |
| Client to server boundary | T | A caller edits a file outside the unit config or reads a secret from the job log. | fail closed | Validation failure fails closed with no job and no forge call. | Invalid edit leaves no job and no commit. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Validate edit | Edit fails validation | No retry. Caller fixes the path or value and sends a new edit. | No job starts. No forge call. |
| Read files at base commit | Base file read fails with retryable forge error | Retry with backoff within 5 attempts of the deliver phase. | Job stays running. No commit. |
| Check base against branch head | Key changed after base or head moved | No retry. Caller rebases on the latest commit and sends a new edit. | Job is failed. No commit pushed. |
| Push commit with job trailer | Forge answers 4xx on commit | No retry. Job fails with the refused class. | Job is failed. No commit pushed. |
| Push commit with job trailer | Forge answers transport error, timeout, 429, or 5xx on commit | Retry with backoff. Fail after 5 attempts. | Job stays running during retries, then failed. At most 1 commit for the job. |
| Record commit in job | Server crashes after forge commit and before job record names the commit | Durable retry scans the branch head for the trailer Dustpan-Job holding the job ID and records it. No second commit. | Job is succeeded with 1 commit recorded. |
| Close job on next final state version | No final state version arrives | No retry of the commit. Job expires. | Job expires after 14 days. |

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407, open in another pull request): a feature that needs the server to act is not available without runners. The API says why.

- **Which phases act.** The deliver phase writes a commit to the forge, so the server acts. The server needs a runner pool for it. The record of the commit, the close on the next final state version and the expiry change records in the server only. They need no runner pool.
- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the NEW sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the NEW code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`write-back`). The first change that lands adds the sentinel and the code. Each later change reuses them. The branch `pm/runner-required-server-actions` (pull request 4743, open) defines them, for example in `openspec/changes/ephemeral-units/design.md`.
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **Where write-back runs.** The deliver phase still runs in the server on the durable runner, as ADR 101 decision 3 says. The pool is a condition of the feature. It does not move the deliver phase to a runner.
- **When.** The check runs at the edit request, before the server starts a job. It runs again at the start of the deliver phase, before any forge call, because a person can delete the last pool after the edit. This second check also covers a write-back job that the jobs route started. A due check makes no forge call, fails the job with the code, and writes an audit entry with the code.
