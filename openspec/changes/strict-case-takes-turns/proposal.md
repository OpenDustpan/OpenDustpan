Roadmap: `docs/roadmap.md:659` (A strict case takes turns). Issue: #4144.

## Why

**Persona: developer.** A developer changes one workspace while another team applies to it. The change reads a data source, so the server cannot prove it disjoint. Today the register route accepts its claim when the addresses differ. The apply then runs, and the server refuses the state upload with 423 after the provider calls are done. The developer needs the refusal before the apply, with the reason, and a record of the case.

The user path this change must make work:

1. **API.** Start two runner jobs on one workspace. Job A holds an accepted claim and applies. The saved plan of job D reads a data source. Job D registers its claim.
2. **API.** The server refuses the claim of D before any provider call. Job D ends as `blocked`. Its reason names the claim of A and the case `data-source`.
3. **API.** The read of job D (`GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}`) shows the state and the reason. `docs/guides/refused-claims.md` gives the command.
4. **API.** After the claim of A ends, the developer starts a new job. Its plan uses the current state version. Its claim is accepted, and no other claim is accepted until it ends.
5. **Docs page.** The history of the workspace names the case `data-source` on the state version of the new job.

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

Out of scope:

- The other five strict cases of ADR 302 decision 2. Their guards in the upload stay as they are.
- A claim of the local `dustpan` wrapper. It has no stored plan on the server, so the server proves nothing about its data sources before the apply. The upload refuses them, as today. A change of the local wrapper must close this gap.
- A queue for the whole-unit lock. `local-run-without-wrapper` expected one from this change. The accepted requirement "Blocked status is final" leaves no job to queue, so that change now has an open question.
- A start of a blocked job by the server. The accepted requirement "Blocked status is final" of `concurrent-claims` stays.
- A runner that registers its claim by itself, and the start of an apply job. Neither is on main (`rg -l "PathWorkspaceClaims|/runner/v1/workspaces" --glob '*.go' --glob '!*_test.go' .` prints only files of the server in `internal/api`), so the e2e step registers the claim with the job token, as the e2e steps of claims do today.
- Splitting a plan with `-target`.

## Slices

One pull request for each slice, in this order:

1. The reader of the stored plan (tasks 1). It has no caller, so it changes no behavior.
2. The strict claim at the register route (tasks 2).
3. The upload of a strict claim, the history, the docs page and the e2e step (tasks 3 and 4).

## Usability

Where the path still costs the person time or surprises them:

- The roadmap says that the strict change "starts its apply only after the apply of A ends". Here a new job does that, not the blocked one.
- The developer starts a new job by hand after a block. The reason of the blocked job says which claim to wait for.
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
- Effect: The refusal of a strict claim happens at the register route. The job ends as blocked. Only the local wrapper tries again.
- Conflict: none. The earlier text of this change started the blocked job again. That text is removed.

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
- Does the server start a blocked job again? No. ADR 302 decision 2 gives the retry to the local wrapper only, and the accepted requirement "Blocked status is final" asks for a new job.
- Where does the server learn that a plan reads a data source? From the stored plan of the job. A field of the request is a statement of the caller, and a wrong statement loses state.
- What does the server do when it cannot read the plan? It treats the claim as strict, and it names the case `data-source-unproven`. A refusal of the claim would stop each job with no readable plan, also when no other claim is live.
- Is a data source in a plan without a read during the apply also strict? Yes. ADR 302 decision 2 names data sources with no exception.
- Does a claim hold after the job plans again? No. The case comes from one stored plan, so the claim names it, and the apply gate compares it.
- Can the runner send a wrong readable plan? Yes. The server cannot compare the readable plan with the plan that the runner applies. The guard of the upload stays for that case.
- Can a strict claim use an older base? No. The upload commits a whole document, so an older base would remove the change of another version.

Second pass: a reviewer with no part in the text did it. The reviewer was not a model of another provider, which the rules of this directory ask for. The person who merges can ask for one.
