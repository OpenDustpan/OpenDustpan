## Context

The Forge port calls a new method Dispatcher.ReviewRequest on the existing trigger.Dispatcher port. The dispatcher starts plans only through the job service.

## Decisions

1. **Paths filter and push dispatcher.** Trigger gains a field of the type `trigger.Paths`. Its text is unexported. `NewPaths` refuses an empty, absolute, escaping or repeated pattern, and `Trigger.Validate` checks a stored filter again. An empty list is a filter that nobody set. `EffectivePaths` then gives the working directory from the unit settings, at each read. The dispatcher keeps triggers of the same repository and branch whose paths touch the changed files, refuses a fork push with an audit entry, and starts the newer plan before it cancels the older one.

## Structure

`trigger.Paths` is comparable, so that the check of a run-as binding still compares whole triggers. A filter that nobody set matches no file by itself: the caller must take the directory of the unit, so no code path has an open filter by mistake.

`triggersvc.MatchPush` is a function with no store and no Git host. The caller reads the facts of the push through the Git host API and gives them to it. The field `Push.SameRepository` is false by default, so a caller that does not know the origin of the head gets `triggersvc.ErrFork`. The dispatcher and the audit entry use the reason that the function returns. The reason `paths-unknown` starts a plan too: the server could not compare the changed files with the paths. The compare has a limit of steps, because a person who can push chooses the names of the files. The settings of a unit hold the name of a repository and not its ID, so a renamed repository gives `other-repository` until a person changes the settings.

## Risks

- A fork push must never run author code.
- A truncated changed-file list must never skip a plan silently.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | The route builds the filter with `NewPaths`, which rejects an invalid pattern. | Save a trigger with dot-dot, absolute and empty patterns and show the refusal. |
| port adapter | The store refuses a trigger whose stored paths fail `Trigger.Validate`, at a write, a read and a restore. | Put a trigger with the paths `../x`, change a stored row to `../x`, and show the refusal of each. |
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
| Forge boundary | E | A fork push runs author code. | boundary check | `NewPaths` and the intake accept only an allowlisted paths pattern and a known fork flag. | Save a trigger with a dot-dot pattern and send an event with no fork flag; both are refused. |
| Forge boundary | E | A fork push runs author code. | encode or contain | A changed file name is only compared with the paths. No code opens a file with that name. | Send a changed file named with dot-dot segments and show that it counts as a change of each path, and no code opens it. |
| Forge boundary | E | A fork push runs author code. | limit | The open-job limit and a cap per push bound the plans of one push. | Send a push that touches 500 units and show that the plans stay within the cap. |
| Forge boundary | E | A fork push runs author code. | authorize at point of use | The job service checks the run-as principal at each start. | Start a plan for a principal with no start grant and show the refusal. |
| Forge boundary | E | A fork push runs author code. | fail closed | Refuse a fork push or a missing fork flag with an audit entry. | Send a fork push and show that no plan starts. |
| Forge boundary | I | The code of a branch that is not protected reads a cloud credential in its plan. | fail closed | No profile opens for such a plan; an unreadable branch protection counts as not protected. | Fail the protection read and show that no profile opens. |
| Server boundary | I | A plan that is not a push plan, of a ref that is not protected, reads a cloud credential. | authorize at point of use | The profile open reads the ref of the job, not its source kind. Under `none`, a ref that is not protected opens no profile. | Start an api, a schedule and a trigger plan of an unprotected ref, each with a profile, and show `job.ErrSecretsWithheld` and no open. |
| Server boundary | I | A plan with no ref (a start by a commit hash or by a file set) reads a cloud credential. | fail closed | A plan with no ref counts as a plan of a ref that is not protected. | Start a plan by a commit hash and a plan by a file set, each with a profile, and show `job.ErrSecretsWithheld` and no open. |

## Contracts

**trigger.Paths**

- Invariant: Each pattern is a clean relative path. No pattern is in the list twice. The list has at most 64 patterns.
- `NewPaths`: pre: none. Post: the paths hold the patterns as given, or the call returns `trigger.ErrInvalid` that names the pattern. It changes no pattern.
- `EffectivePaths`: pre: a valid trigger. Post: at least one path, and the level that gave it.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Replace the older plan | The cancel of the older plan fails. | No retry; the newer plan proceeds. | The newer plan is queued. |

## The ref decides (owner decision N4, 2026-12-05)

Owner decision N4, option B (ADR 409 decision 1; amends ADR 405 decision 1): "The ref decides for every source kind. An unprotected ref, or a start by hash or file set, opens no profile under `none`."

- The profile open reads the ref of the job location and its protection. It does not read the source kind.
- A job with an empty ref (a start by a commit hash or by a file set) opens no profile under `none`.
- An unreadable protection counts as not protected.
- The source kind stays in the record of the job. It does not change the profile rule.

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the sentinel `runner.ErrPoolRequired`. Main has this check for the save. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the code `runner.pool-required`. Main has the sentinel and the code. The errorArgs of a save are `purpose` (`jobs`) and `feature` (`run-triggers`).
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request that sets up the feature. It runs again when the work is due, because a person can delete the last pool after the setup. A due check starts no job and writes an audit entry with the code.
