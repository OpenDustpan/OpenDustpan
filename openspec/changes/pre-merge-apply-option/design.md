## Context

Apply after the merge is the default. Pre-merge apply is an explicit per-unit option. The plan on the exact branch head comes from the pull request automation work. The approval comes from the approval mirror work. The change `report-plans-on-review-request` adds applyTiming at each level.

## Decisions

1. **Pre-merge apply reads the effective applyTiming.** This change stores no setting. Until it lands, the server refuses a write of pre-merge, so no stored value starts to apply after an update. The values are pre-merge and post-merge (default).
2. **Branch apply needs approval and plan on the exact commit.** An approved review request starts an apply from the branch only when the effective value of the unit is pre-merge, the approval targets the current head SHA, and a plan exists on that SHA.
3. **Pin SHA and re-check before first change.** Pin the SHA in the job and fetch the SHA, not the branch name. Re-check the head at start and before the first change. A forge check failure fails closed with no change and a record.
4. **One writer per unit.** The branch apply takes the unit lock. A second branch apply or a post-merge apply on the same unit while the lock is held is refused as locked. Each start writes an audit entry with the starter and the pinned SHA. A restarted job re-runs both checks.
5. **Toggle does not stop a running job.** A change of the option while an apply runs does not stop that run.
6. **Units decide alone.** The effective value of each unit decides for that unit. A wider level can give or force that value.
7. **Docs state the option is not recommended.** The docs page states the project does not recommend pre-merge apply.

## Structure

Unexported type preMergeGuard built only by its constructor, which checks applyTiming, the approval SHA, the plan SHA and the pinned SHA.

## Risks

- A team enables the option and applies unmerged code.
- The branch head moves after approval, at start, or before the first change.

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant A as Namespace administrator
participant S as Server
A->>S: set applyTiming
A->>S: approve review request
S->>S: pin SHA and re-check head
S->>A: apply or refuse
```

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> post_merge
post_merge --> pre_merge
pre_merge --> pinned_job
pinned_job --> applied
pinned_job --> refused
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| correctness | 100 | percent of default-unit branch requests refused with named option | branch apply refusal |
| safety | 0 | changes applied after head move before first change | pinned apply |

## Contracts

**unit-settings**

- Invariant: the effective applyTiming is post-merge unless a level that applies sets pre-merge
- Invariant: effective value is visible in the API
- `Branch apply on exact head`: pre: applyTiming is pre-merge; approval targets the current head; plan exists on that head. Post: job is pinned to the approved commit SHA.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| start branch apply | branch head moves after approval | re-approve and re-plan, then request again | no job started |
| pinned apply runs | branch head moves before first change | re-approve and re-plan, then request again | job stopped without the change |
| pinned apply runs | forge check fails at re-check | request again when the forge answers | job stopped without the change |
| start branch apply | two requests race on one unit, or a post-merge apply holds the lock | request again after the running job ends | one job runs, one refused as locked |
| job restart | server restarts during a pinned job | the restarted job re-runs both checks | no change without a matching head |

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407, open in another pull request): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the NEW sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the NEW code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`pre-merge-apply`). The first change that lands adds the sentinel and the code. Each later change reuses them.
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request, before any write. If the last pool goes away after the check, the existing failure path of the job start applies. When no pool exists, that failure path writes an audit entry with the code `runner.pool-required` and leaves no queued job.
