Roadmap: [M8, test 4](../../../docs/roadmap.md#L658). Issue: #4144. Original decision: [proposal at 8e4836437, line 116](https://github.com/OpenDustpan/OpenDustpan/blob/8e4836437/openspec/changes/strict-case-takes-turns/proposal.md#L116).

## Why

**Persona: developer.** A developer changes one workspace while another team applies to it. The change reads a data source, so the server cannot prove it disjoint. Today the register route accepts its claim when the addresses differ. The apply then runs, and the server refuses the state upload with 423 after the provider calls are done. The developer needs the refusal before the apply, with the reason, and a record of the case.

The user path this change must make work:

1. **API.** Start two runner jobs on one workspace. Job A holds an accepted claim and applies. The saved plan of job D reads a data source. Job D registers its claim.
2. **API.** The server refuses the claim of D before any provider call. Job D ends as `blocked`. Its reason names the claim of A and the case `data-source`.
3. **API.** Read job D with `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}`. It shows the blocker, the case and the wait. The runner can take another job.
4. **API.** End the claim of A. Submit no other job. The job service checks access and policy again and starts one new job E. D stays blocked. Each job links to the other. E plans from the current state and registers a new claim. Only a fresh approval for that plan can allow an apply.
5. **Docs page.** After the approved apply, the workspace history names job E and the case `data-source`.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The claim of a strict job finds an accepted claim, or a claim finds an accepted strict claim | 409 `claim-overlap` with the blocking claim and the case. The job ends as `blocked`. | the job read of `docs/guides/refused-claims.md` |
| A strict claim names a base that is not the current state version | 422, as for a stale base today | `tofu plan` |
| A direct state write arrives while a strict claim is live | 423 `state-version.whole-unit-locked` with the holder and the case. The answer to an upload names neither, because the upload URL gives no permission to read them. | the job read of `docs/guides/refused-claims.md` |

## What Changes

- The server reads the stored plan of the job when a runner job registers a claim. The register request gets no new field.
- A plan that reads a data source makes the claim strict with the case `data-source`. A plan that is missing, or that the server cannot read completely, makes the claim strict with the case `data-source-unproven`.
- A claim holds for the plan that the server read. A job that plans again needs a new claim.
- A strict claim conflicts with every accepted claim of the workspace, in both directions. The refusal is the refusal that exists today, with the case in place of the shared address.
- The upload of a strict claim commits the whole state document, because nothing else can change the state while the claim is live.
- The history names the case of a state version that a strict claim made.
- The service keeps a durable FIFO wait for a runner refused by the strict rule. It starts a fresh plan automatically on release. The wait survives a restart.

Out of scope:

- The other five strict cases of ADR 302 decision 2. Their guards in the upload stay as they are.
- A claim of the local `dustpan` wrapper. It has no stored plan on the server, so the server proves nothing about its data sources before the apply. The upload refuses them, as today. A change of the local wrapper must close this gap.
- Plain local lock holders belong to [local-run-without-wrapper](../local-run-without-wrapper/specs/concurrent-applies/spec.md#requirement-runner-job-waits-for-plain-holder) (#4120). That change shares the FIFO order before dispatch. A refusal against a plain holder has no automatic successor.
- Reopening a blocked job, automatic apply and reuse of approval.
- A runner that registers its claim by itself, and the start of an apply job. Neither is on main (`rg -l "PathWorkspaceClaims|/runner/v1/workspaces" --glob '*.go' --glob '!*_test.go' .` prints only files of the server in `internal/api`), so the e2e step registers the claim with the job token, as the e2e steps of claims do today.
- Splitting a plan with `-target`.

## Slices

The slices and their dependencies:

1. The reader of the stored plan (tasks 1). It has no caller, so it changes no behavior.
2. The strict claim at the register route (tasks 2).
3. The upload of a strict claim and the history (tasks 3). Task 4.1 tests the upload path.
4. Automatic continuation (tasks 5) needs the strict refusal from task 2. The M8 test needs both paths. Repeat the guide and usability checks in 4.2 and 4.3 after task 5.5, before archive in 4.4.

## Usability

Where the path still costs the person time or surprises them:

- The original job stays blocked. Its wait shows whether the service is waiting, has started a successor or has stopped, and why.
- The developer submits once. Approval of the fresh plan is a separate decision because the state and the planned changes can differ.
- A plan that the server cannot read takes turns, also when it reads no data source. A plan with an ephemeral resource is one example. The case `data-source-unproven` says so, so the person can tell the two apart.

## What main already does

Each fact names its file on main. The change specifies only the difference.

- The register route refuses a claim that shares an address with an accepted claim, and blocks the job. (`pkg/workspace/claim_register.go`, `internal/api/runnerapi/claims.go`)
- The upload refuses each state with a data resource under a claim, with 423. (`pkg/workspace/claim_merge.go`, function `checkStrictContent`)
- A blocked job is final. (`openspec/specs/concurrent-claims/spec.md`, requirement "Blocked status is final")
- The server stores the readable plan of a plan phase, and one port opens it. (`pkg/job`, method `ArtifactReader.OpenPlanPart`)
- No code reads the stored plan for a claim. Proof: `rg -n "OpenPlanPart" pkg/workspace internal/api/runnerapi/claims.go` prints nothing.

## ADR check

**ADR 302: Milestone 8: concurrent applies on one state** (owner-tagged (all decisions)).

- Decisions that apply: 2 (current).
- Changed by: ADR 368 extends decision 6; ADR 369 extends decision 6. Chain to the end: ADR 368, ADR 369, ADR 370, ADR 378, ADR 394.
- Current rule: this ADR, with ADR 368, 369.
- Quote: "The server refuses overlapping claims before anything runs."
- Quote: "A runner job turns the refusal into the status "blocked"."
- Quote: "Work that the server cannot prove disjoint takes turns."
- Effect: The local wrapper retries its claim. The job service keeps the refused job terminal and starts a distinct job after release.
- Compatibility: [Blocked status is final](../../specs/concurrent-claims/spec.md#requirement-blocked-status-is-final) requires a new job and claim. The service supplies both.

**ADR 368: Concurrent applies: apply claims, the server serial, fences and the closure test** (owner-tagged (all decisions)).

- Decisions that apply: 2, 3, 4 and 7 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "This ADR adds no case to the six cases of ADR 302 decision 2 and takes none away."
- Quote: "the merged state version gets the serial of the current state version plus 1"
- Quote: "The history shows the apply claim and the job of each merged state version."
- Effect: `data-source-unproven` is the data source case with a plan that proves nothing. It is not a seventh case. The state version of a strict claim keeps the server serial, the parent, the base and the claim ID.
- Conflict: none.

**ADR 369: The actor of a job: trust rules, conditions on token claims, and external service principals** (owner-tagged (all decisions)).

- Decisions that apply: 1 (extended).
- Changed by: ADR 370 changes a point of "Not decided here"; ADR 378 extends decision 1. Chain to the end: ADR 370, ADR 378, ADR 394.
- Current rule: this ADR, with ADR 370, 378.
- Quote: "A TFE-compatible request names its apply claim through the job token."
- Effect: The e2e step writes state through the TFE-compatible routes with the job token.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Which strict case does this change cover? Data sources only. The other five are out of scope.
- Who starts the new job? The job service does, as in #4144. The runner never retries the blocked job.
- Where does the server learn that a plan reads a data source? From the stored plan of the job. A field of the request is a statement of the caller, and a wrong statement loses state.
- What does the server do when it cannot read the plan? It treats the claim as strict, and it names the case `data-source-unproven`. A refusal of the claim would stop each job with no readable plan, also when no other claim is live.
- Is a data source in a plan without a read during the apply also strict? Yes. ADR 302 decision 2 names data sources with no exception.
- Does a claim hold after the job plans again? No. The case comes from one stored plan, so the claim names it, and the apply gate compares it.
- Can the runner send a wrong readable plan? Yes. The server cannot compare the readable plan with the plan that the runner applies. The guard of the upload stays for that case.
- Can a strict claim use an older base? No. The upload commits a whole document, so an older base would remove the change of another version.

The earlier review covered the preceding proposal. The [implementation decisions](design.md#automatic-continuation) are agent proposals.
