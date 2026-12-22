## Context

The OpenTofu cloud block drives runs through the TFE-compatible API. ADR 254 ships speculative plans on runners. The apply stays open in ADR 254 decision 10, so the roadmap step stays partly open until the partial scope is accepted.

## Decisions

1. **Keep slice 1 unchanged.** Upload a configuration version as a file set with archive checks. Start a plan job with source kind cli and only the fixed arguments refresh, refresh-only, target-addrs, replace-addrs and is-destroy. Seal run variables. Read the log through a signed URL. Answer poll routes without 404. Refuse every apply route. The adapter check runs before a run exists. The gate check runs after, so the run ends as errored.
2. **Leave the apply for its own ADR.** The apply mapping, the stored plan, auto-approve, the saved plan of -out and the remote backend stay open. Cancel of a plan cancels its job. Masking covers the exact value across chunk bounds. Derived values stay a documented limit. A rotation of the log URL signing key ends live URLs, and the CLI asks the runs API for a new one.

## Structure

Unexported type remotePlan with constructor newRemotePlan that checks the workspace execution mode, the speculative flag, the allowlisted arguments and the pool before it makes a job spec, so no caller builds a remote plan without the checks.

## Risks

- A secret run variable leaks into a log, an audit entry or an answer.
- Masking covers only the exact value; a value derived from a secret is not masked.
- The CLI polls a route that answers 404 and stops.
- A signed log URL replays for another job or principal.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| TFE adapter | Allows only speculative uploads on agent workspaces with allowlisted arguments and refuses every apply route. | Send speculative=false, an unknown argument, a bad archive and actions/apply directly to the adapter. |
| job service | Checks the run action on the unit and the change.propose gates before the plan job starts. | Start a plan without the grant and with a gate refusal; no job starts. |
| HTTP handler | Binds the log URL to one job, phase and principal, checks the read action at mint and at read, and masks values. | Replay the URL for another job or after expiry; send a secret split across chunks. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant C as tofu CLI
participant A as TFE adapter
participant S as job service
participant R as runner
C->>A: upload configuration version
A->>S: start plan job
S->>R: claim plan phase
C->>A: poll run and read log-read-url
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[internal/api/runnerapi]
P2[pkg/runner]
P3[pkg/runner/runnertest]
P1 --> P2
P3 --> P2
```

States on main in the touched packages:

```mermaid
stateDiagram-v2
online
offline
draining
must_rejoin
retired
```

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> planning
planning --> planned
planning --> errored
planned --> [*]
errored --> [*]
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| signed log URL lifetime | 15 minutes past phase end | minutes | one plan phase read |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph CLI[CLI trust zone]
C[tofu CLI]
end
subgraph SRV[Server trust zone]
A[TFE adapter]
S[job service]
L[signed log read]
end
subgraph RUN[Runner trust zone]
R[runner and launcher]
end
C --> A
A --> S
S --> R
C --> L
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| CLI to server | I | A secret run variable leaks into a log, an audit entry or an answer, or a log URL replays for another job. | boundary check | Adapter accepts only speculative uploads and allowlisted arguments. | Send a bad archive and an unknown argument. |
| CLI to server | I | A secret run variable leaks into a log, an audit entry or an answer, or a log URL replays for another job. | encode or contain | Variables are sealed in the job spec and masked in the log. | Send a secret variable and check log, audit entry and answer. |
| CLI to server | I | A secret run variable leaks into a log, an audit entry or an answer, or a log URL replays for another job. | limit | Log URL is bound to one job, phase and principal with a short expiry. | Replay the URL after expiry. |
| CLI to server | I | A secret run variable leaks into a log, an audit entry or an answer, or a log URL replays for another job. | authorize at point of use | Handler checks the log read grant at mint and at read. | Remove the grant after mint and read. |
| CLI to server | I | A secret run variable leaks into a log, an audit entry or an answer, or a log URL replays for another job. | fail closed | Expired or unbound reads fail with no partial secret. | Read for another principal. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Configuration version upload | Upload or archive check fails | The CLI stops with the JSON:API error; no job starts | no run, no job |
| Gate and authorization check | Gate refusal or missing grant after the run exists | No retry | run errored, job not claimed |
| Signed log read | Log URL expired or key rotated | The CLI asks the runs API for a fresh log-read-url and resumes | job keeps running, log read resumes |

## ADR check

Agent proposal for #917. The mapping below still needs the short decision requested in the issue. This change neither records acceptance nor enables remote execution.

- In `docs/adr/INDEX.md`, ADR 254 replaces ADR 25 decisions 1 and 3 in part. Decisions 2 and 9 (untagged) still say “Opt in for each workspace” and “Each route has its e2e step first.” Decision 4 says “The job runs on the pool that the workspace names.” Follow 300 (signed log), 310 (options and per-run values) and 350 (agent boundary). None replaces 2 or 9.
- ADR 350.4 (tagged, current) says “the server does not serve the TFE agent pool API.” Its consequences explicitly preserve the workspace field. Keep the token refusal in `internal/api/tfe/routes.go`. Add no pool lookup route, management, token issuance or agent protocol. RFC 30 option 6(a) proposes read-only projection. #917 requests writable workspace settings. Draft #5682 proposes a last-pool guard and #5678 concerns apply. Neither supplies authority to activate this mapping.
- Tagged constraints from the same index apply. ADR 362.1 “Stable IDs” (363, 424, 435), 343.4 “A pool may have more than one purpose” (396), 407.5 “Without a runner, the feature is unavailable” (409, 412, 413) and 417.4 “come only from the trusted source” (current) retain stable references, jobs eligibility and trusted routing. No proposed revision, upload or run argument chooses the pool.

## Workspace contract proposed for #917

On main at `e15d1c410e64`, `internal/api/tfe/routes.go` lacks workspace PATCH. In that package, `workspaces.go` builds local documents in `workspaceDocument` and derives queue permission from `unit:write`. In `tfe.go`, `entitlementSet` answers false. Preserve these paths in every preparatory build.

### Write and read

Start with `PATCH /api/v2/workspaces/{id}`. Resolve the immutable workspace and its current unit in the same namespace. Require JSON:API type `workspaces`. Allow absent body ID as sent by the SDK, reject a different ID with 409. Malformed JSON or duplicate keys give 400. Reject unsupported combinations with 422. Return JSON:API errors with safe field pointers, never raw values.

| Requested attributes or relationship | Result |
| --- | --- |
| New or legacy unit, no explicit mode | Local, even with a unit pool, namespace default or one available runner |
| `execution-mode: agent` | Require an explicit eligible pool ID in this request or already on the unit. Never select by name, list order, sole pool or inherited default. |
| Pool only | Replace the explicit pool on an agent workspace. Refuse on local to avoid changing other jobs through an implicit opt-in. |
| `execution-mode: local` | Allow omission, empty pool string or null relationship. Detach the TFE relationship and retain native pool settings for other jobs. Refuse a nonempty pool with local. Allow recovery even after pool loss. |
| Hosted `remote`, inherited/default mode, unknown or null mode, deprecated `operations`, empty patch or clearing the pool while agent | Refuse with 422. OpenDustpan has no hosted executor. |

Accept `data.attributes.agent-pool-id` or `data.relationships.agent-pool.data` with type `agent-pools` and the same stable `rp-` ID. Require agreement if both occur. Reject malformed linkage and null scalar IDs. Return 200 with the same projection as reads by ID, name and authorized list. Agent exposes the ID in the attribute and relationship, without pool details or links. Local omits the ID and has null linkage. A native settings read returns the actual unit pool in either mode.

Wire evidence comes from `hashicorp/terraform-provider-tfe` v0.84.0, `internal/provider/resource_tfe_workspace.go` (resourceTFEWorkspaceUpdate and AgentPool.ID read) and `resource_tfe_workspace_settings.go` (updateSettings), and its `hashicorp/go-tfe` v1.112.0, `workspace.go` (WorkspaceUpdateOptions, UpdateByID, Workspace) and `agent_pool.go` (AgentPool). UpdateByID sends PATCH directly. Changes can arrive separately. Settings can send an empty pool for local or synthesize remote. Fixture both resources including companion fields. Accept explicit true `setting-overwrites` for mode or pool and echo effective overrides. Reject inheritance and unrelated changes atomically. Allow only proven unchanged companion values such as the current name or working directory and supported fixed defaults. An unrepresentable sharing or apply setting must fail, even in a mixed request. This is a bounded provider subset.

### Authority and routing

Use the native settings policy (`internal/api/settings/{routes,serve}.go`, `pkg/identity/identity.go`). Check `unit:read` for visibility then `unit:manage` for PATCH before protected pool reads. Preserve concealed 404 and visible denial 403. Neither state write nor `namespace:manage-runners` substitutes for manage. Refuse job-token mutation. Use `unit:run-plan` for agent queue permission and plan admission, then the existing change.propose gates. Poll requires `job:read`, logs additionally `job:read-logs`, cancel additionally `job:cancel` (`internal/api/jobs/{start,routes}.go`). Keep local permissions unchanged.

Store an opt-in bit alongside trusted unit settings. Use `pkg/unitsettings.Settings.Pool` as the sole routing reference. Share the version, fence and audit transaction of the settings write. Merge only requested fields, preserve unrelated values, reject stale versions with 409 and roll back both fields on failure. Native edits preserve mode and validate any replacement. Require explicit local before clearing or resetting an active binding. Serialize deletion against **each selected ID**, even if another jobs pool remains. Block deletion while referenced. A rename keeps routing, a recreated name cannot inherit it.

Use one eligibility check for entitlement, binding, projection and dispatch. Verify the returned ID, namespace and jobs capability (`pkg/unitsettings/validate.go`, `internal/unitsettingssvc.Service.checkPool`, `pkg/runner/runner.go`, Pool and CheckJobPool). Main has a single Purpose and no pool enabled bit. Treat disabled runner support as unavailable. If a pool disable flag lands, filter it at every check and serialize disable like deletion. A sweeps-only pool never qualifies. Count a configured jobs pool even between runner connections so transient disconnects do not switch execution sites. Queue availability does not guarantee a live worker.

After authorization, no eligible jobs pool on agent opt-in or run gives 409 `runner.pool-required` with meta arguments `purpose=jobs`, `feature=remote-plans` (existing runner.ErrPoolRequired and `internal/errcode/catalog_runner.go`). With eligible alternatives, a missing or invalid selection gives 422 `unit-settings.pool-unknown` on PATCH (`internal/api/settings/settings.go`) and a stale binding gives 409 on use. Never substitute another pool. Failed dependency reads give 5xx, never false or local.

### CLI bootstrap and activation

Keep `enforceDiscovery` (namespace read or a scoped grant, concealed 404 otherwise). After activation only, advertise namespace `operations` when the entire speculative path is available and an eligible pool exists. Do not require a first agent workspace to discover capability. Return agent only for an opted-in unit with a valid binding and that capability. Keep other units local even in the same namespace.

OpenTofu `073d2cd`, `internal/cloud/backend.go` and `backend_{plan,apply}.go` (trace in `docs/research/m5-precedents.md` §1.2–1.3) runs locally on forced local, false entitlement **or** exact local mode. It ignores pool linkage. A false entitlement alone cannot produce the spec's run refusal. For restored or unavailable agent bindings fail direct workspace reads with 409 before dispatch and suppress broken entries in discovery lists. Preserve direct run refusal independently. Keep local recovery PATCH independent of the agent read projection. Do not downgrade stored agent intent. Clients can cache discovery across a configuration change or force local themselves. The server cannot fence workstation execution. Revalidate identity, grants, unit version and selected pool at enqueue and claim, including retries. Reject changed bindings instead of rerouting queued work.

Build the real cloud-block test first. Compose candidate routes only in the isolated e2e server with production handlers, stores, authentication and runner protocol. This breaks the bootstrap cycle without a shipped switch or fabricated CLI responses. Bootstrap with a manager PATCH, then plan as a separately authorized developer. Main omits both apply precheck fields. For agent only, set `can-update` from actual PATCH authority and keep `can-queue-apply` false. Test apply on a non-VCS workspace as a manager with plan access. Trace the server refusal under ADR 254.7 separately from a plan-only user's client-side refusal. Keep activation separate until that trace passes. The remote backend waits for its own evidence.
