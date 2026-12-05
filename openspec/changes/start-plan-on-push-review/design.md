## Context

The Forge port calls a new method Dispatcher.ReviewRequest on the existing trigger.Dispatcher port. The dispatcher starts plans only through the job service.

## Decisions

1. **Paths filter and push dispatcher.** Trigger gains an unexported paths field that only NewTrigger sets. Empty input defaults to the cleaned working directory. An empty, absolute or escaping pattern fails the constructor. The dispatcher keeps triggers of the same repository and branch whose paths touch the changed files, refuses a fork push with an audit entry, and starts the newer plan before it cancels the older one.

## Structure

Trigger holds an unexported paths field that only NewTrigger sets, so no stored trigger has an open filter.

## Risks

- A fork push must never run author code.
- A truncated changed-file list must never skip a plan silently.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | NewTrigger rejects an invalid paths pattern. | Save a trigger with dot-dot, absolute and empty patterns and show the refusal. |
| fail closed | The dispatcher refuses a fork push or a missing fork flag with an audit entry. | Send a fork push and show that no plan starts. |
| authorize at point of use | Each profile open of a plan, for every source kind, checks the protection of the ref again. It opens no profile for a ref that is not protected, and for a plan with no ref (a start by a commit hash or by a file set). | Start a forge plan of an unprotected branch that needs a profile and show `job.ErrSecretsWithheld` and no open. Start a forge plan of a protected branch, remove the protection before the profile open, and show no open and a denied audit entry. Start an api plan of an unprotected ref, a plan by a commit hash and a plan by a file set, each with a profile, and show no open for each. |

## Diagrams

Today: `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` on main (from the route table and the handler body, route row internal/api/triggers/routes.go:93, handler internal/api/triggers/serve.go:123).

```mermaid
sequenceDiagram
participant C as Client
participant R as GET route
participant H as listTriggers
participant AZ as Authorizer
participant Fmanager as manager
C->>R: GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers
R->>AZ: no action (ScopeAuthorized)
R->>H: listTriggers
H->>Fmanager: List
H-->>C: answer
```

After this change:

```mermaid
sequenceDiagram
participant F as forge port
participant D as dispatcher
participant J as job service
F->>D: ReviewRequest
D->>J: start plan
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/source]
```

New imports of this change (each one allowed by the module rules):

- `pkg/forge` imports `pkg/trigger`
- `pkg/trigger` imports `pkg/job`

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> queued
queued --> running
running --> superseded
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Push to plan start latency | 5 | seconds at p95 | one push that matches up to 20 units |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph Forge[Forge boundary]
F[Forge host]
end
subgraph Server[Server boundary]
I[Push intake]
D[Dispatcher]
J[Job service]
end
F -->|push| I
I --> D
D --> J
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Forge boundary | E | A fork push runs author code. | boundary check | NewTrigger and the intake accept only an allowlisted paths pattern and a known fork flag. | Save a trigger with a dot-dot pattern and send an event with no fork flag; both are refused. |
| Forge boundary | E | A fork push runs author code. | encode or contain | Changed file paths are cleaned and matched with a containment check against the working directory. | Send a changed file named with dot-dot segments and show that it matches no trigger. |
| Forge boundary | E | A fork push runs author code. | limit | The open-job limit and a cap per push bound the plans of one push. | Send a push that touches 500 units and show that the plans stay within the cap. |
| Forge boundary | E | A fork push runs author code. | authorize at point of use | The job service checks the run-as principal at each start. | Start a plan for a principal with no start grant and show the refusal. |
| Forge boundary | E | A fork push runs author code. | fail closed | Refuse a fork push or a missing fork flag with an audit entry. | Send a fork push and show that no plan starts. |
| Forge boundary | I | The code of a branch that is not protected reads a cloud credential in its plan. | fail closed | No profile opens for such a plan; an unreadable branch protection counts as not protected. | Fail the protection read and show that no profile opens. |
| Server boundary | I | A plan that is not a push plan, of a ref that is not protected, reads a cloud credential. | authorize at point of use | The profile open reads the ref of the job, not its source kind. Under `none`, a ref that is not protected opens no profile. | Start an api, a schedule and a trigger plan of an unprotected ref, each with a profile, and show `job.ErrSecretsWithheld` and no open. |
| Server boundary | I | A plan with no ref (a start by a commit hash or by a file set) reads a cloud credential. | fail closed | A plan with no ref counts as a plan of a ref that is not protected. | Start a plan by a commit hash and a plan by a file set, each with a profile, and show `job.ErrSecretsWithheld` and no open. |

## Contracts

**trigger.Trigger**

- Invariant: Stored paths are normalized and never empty.
- `NewTrigger`: pre: Paths patterns do not escape the repository root.. Post: Stored paths equal the normalized input or the default..

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Replace the older plan | The cancel of the older plan fails. | No retry; the newer plan proceeds. | The newer plan is queued. |

## The ref decides (owner decision N4, 2026-12-05)

Owner decision N4, option B (ADR 409 decision 1, open in PR #4764; amends ADR 405 decision 1): "The ref decides for every source kind. An unprotected ref, or a start by hash or file set, opens no profile under `none`."

- The profile open reads the ref of the job location and its protection. It does not read the source kind.
- A job with an empty ref (a start by a commit hash or by a file set) opens no profile under `none`.
- An unreadable protection counts as not protected.
- The source kind stays in the record of the job. It does not change the profile rule.

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407, open in another pull request): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the NEW sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the NEW code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`review-request-plans`). The first change that lands adds the sentinel and the code. Each later change reuses them.
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request that sets up the feature. It runs again when the work is due, because a person can delete the last pool after the setup. A due check starts no job and writes an audit entry with the code.
