---
version: 2
---

Roadmap: `docs/roadmap.md:638` (Serve base per claim and merge atomically.).

Issue: #4127

## Why

**Persona: developer.** A developer changes one workspace with another team at the same time. The developer runs plan and apply through OpenDustpan runners and needs both disjoint applies to land with no lost resource.

The user path this change must make work:

1. **API.** Run tofu plan through a runner job and register a claim for the workspace
2. **CLI.** Run tofu apply from two jobs and read the base state of each claim
3. **API.** Upload new state; the server merges per instance and commits the next serial
4. **E2e.** Check the provider log overlap and the final state in an e2e run
5. **Docs page.** Read merge and strict-case behavior on the docs page

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Base state version is superseded | Server answers 409 with code state-version.base-superseded and message Base state version is superseded. Replan from latest. Run `tofu plan`. | `tofu plan` |
| Upload changes an instance changed after the base | Server answers 409 with code state-version.instance-conflict and message Upload changes instance <addr> also changed after the base. Replan from latest. Run `tofu plan`. | `tofu plan` |
| Strict case holds whole-unit lock | Server answers 423 with code state-version.whole-unit-locked and message Workspace holds whole-unit lock for <case>. Run `dustpan workspace lock show <name>`. | `dustpan workspace lock show <name>` |

This change wires the service core of concurrent-applies-merge-core to the TFE-compatible upload route, maps its errors to the answers above, and adds the e2e step, the docs page and the usability check. It makes steps 1 to 5 reach the person.

## What Changes

- Wire the workspace service to the claim store when available. Resolve the current state from the authenticated job and preserve holder attribution on verified upload denials.

- **SECURITY.** `uploadState` in internal/api/tfe/state_write.go calls `MergeStateUpload` of the workspace service in place of `Upload`. The method has the parameters of `Upload` and gives each version that is not claim-bound to `Upload`, so the existing path keeps its behavior. The upload routes `PUT /api/v2/state-uploads/{id}/{token}` and `PUT /api/v2/json-state-uploads/{id}/{token}` keep the upload scope, with the capability as the credential. A header, a query value or a body of the upload request never selects the merge path.
- Map the NEW sentinels of the workspace service to HTTP answers in `classifyInvalidState` (read, then changed) of internal/api/tfe/errors.go: `ErrBaseSuperseded` to 409 `state-version.base-superseded`, `ErrInstanceConflict` to 409 `state-version.instance-conflict`, `ErrWholeUnitLocked` to 423 `state-version.whole-unit-locked`, and `ErrClaimEnded` to 409 `claim.ended`. Each NEW code gets its catalog entry.
- The JSON rendering upload takes no merge.
- Add the hostile adapter test, the e2e step with the real OpenTofu CLI, the docs page and the usability check.

Out of scope:

- The merge, the claim lookup, the codec field and the service tests: concurrent-applies-merge-core
- Parent pointer, base ID and claim ID on each state version: concurrent-applies-merge-history-audit
- The token claim facts of ADR 369 decision 2: a later change

Depends on:

- concurrent-applies-merge-core

Builds on (not a change):

- ADR 368 on main (pull request #3052)
- ADR 369 on main (pull request #3056)

## Usability

Where the path still costs the person time or surprises them:

- A developer must learn base versus latest reads from the error text alone.
- A refused merge must name the blocking instance or base and the one command that fixes it.
- A strict-case wait must state the case and that the run holds the whole-unit lock.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The upload routes `PUT /api/v2/state-uploads/{}/{}` and `PUT /api/v2/json-state-uploads/{}/{}` use the upload scope: the capability in the path is the credential and no authorizer runs. (`internal/api/tfe/routes.go:402 (Handler.stateWriteRoutes)`)
- The create call passes the job of a job token through `workspace.WithJob` to `BeginStateInCollection`. (`internal/api/tfe/state_write.go:231 (Handler.createStateVersion)`)
- The upload handler calls the `Upload` method of the workspace service. (`internal/api/tfe/state_write.go:299 (Handler.uploadState)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 26: OpenTofu state** (not owner-tagged).

- Decisions that apply: 3 (changed), 7 (current).
- Changed by: ADR 31 changes; ADR 44 changes decision 3; ADR 44 extends decision 6; ADR 45 changes decisions 4 and 5; ADR 220 changes decision 2; ADR 368 changes decision 3. Chain to the end: ADR 31, ADR 44, ADR 45, ADR 220, ADR 368, ADR 35, ADR 221, ADR 281, ADR 239, ADR 335, ADR 62, ADR 273, ADR 286, ADR 363, ADR 272, ADR 340, ADR 364.
- Current rule: this ADR, with ADR 31, 44, 45, 220, 368.
- Quote: "It needs a higher serial than the current state."
- Quote: "A force upload skips the lineage check and the serial check."
- Quote: "The finalize step checks the lock ID, the lineage and the serial again, in one SQL transaction, with the namespace fence (ADR 4)."
- Quote: "A retry of a finalized upload with the same capability and the same content succeeds."
- Effect: This change keeps lineage and fenced finalize checks. Under a live apply claim the server assigns the serial, and the client serial follows the last one of the same claim (ADR 368 decision 2).
- Conflict: none.

**ADR 281: Any S3-compatible store: the database decides which write wins** (owner-tagged (all decisions)).

- Decisions that apply: 11 (current).
- Changed by: ADR 340 changes decision 2. Chain to the end: ADR 340.
- Current rule: this ADR, with ADR 340.
- Quote: "Each write attempt runs with a fixed attempt deadline of 30 minutes."
- Quote: "The deadline covers the blob write and the fenced commit."
- Effect: Each merge attempt runs under the attempt deadline and a refused merge publishes no version, so no orphan version appears.
- Conflict: none.

**ADR 369: The actor of a job: trust rules, conditions on token claims, and external service principals** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "A TFE-compatible request names its apply claim through the job token."
- Effect: The create call carries the job token and names the apply claim. The server stores the claim with the pending version, so the upload by capability needs no job token. ADR 368 "Not decided here" leaves open how the server finds the claim of a TFE-compatible request: this decision answers it.
- Conflict: none.

**ADR 368: Concurrent applies: apply claims, the server serial, fences and the closure test** (owner-tagged (all decisions)).

- Decisions that apply: 2 (current), 3 (current), 4 (current), 6 (current), 7 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "For an upload under a live apply claim, the merged state version gets the serial of the current state version plus 1, and the server writes this serial into the stored state document."
- Quote: "A state version under an apply claim also stores the ID of its base (the state version that the plan of the apply claim used) and the ID of the apply claim."
- Quote: "The commit succeeds only when its parent is still the current state version."
- Quote: "Each upload checks, in its commit transaction, that its apply claim is live."
- Quote: "An upload under an ended apply claim fails with 409 and the code `claim.ended`."
- Quote: "This ADR adds no case to the six cases of ADR 302 decision 2 and takes none away."
- Effect: The merge commits the server serial with a compare-and-swap on the parent, and refuses an upload under an ended apply claim. This change finds the claim through the job stored at create and stores no base ID or claim ID on the version; concurrent-applies-merge-history-audit stores the parent ID, the base ID and the claim ID with the version, so decision 3 is met when both changes are on main. A version that is not claim-bound takes the existing path, so the six whole-unit cases stay as they are.
- Conflict: none.

**ADR 302: Milestone 8: concurrent applies on one state** (owner-tagged (all decisions)).

- Decisions that apply: 2 (current), 6 (current).
- Changed by: ADR 368 extends decision 6; ADR 369 extends decision 6. Chain to the end: ADR 368, ADR 369.
- Current rule: this ADR, with ADR 368, 369.
- Quote: "The server serves each job the state version that the plan used as its base."
- Quote: "The server merges each upload one resource instance at a time."
- Quote: "Work that the server cannot prove disjoint takes turns."
- Quote: "The code of milestone 8 comes after the project owner accepts that RFC as an ADR."
- Effect: This change follows the job-aware merge rule. ADR 368 decides the serial and the fence of each claim. ADR 369 decides the credential of the job on the TFE-compatible path.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Why a separate change? The free implementation ladder finishes tasks of one file and one function. The service core and its tests are one change; the HTTP wiring, the e2e step and the docs page are this change.
- Which HTTP codes? ADR 368: "An upload under an ended apply claim fails with 409 and the code `claim.ended`." The other three follow the error table above: 409 for a refusal that a replan fixes, 423 for a held whole-unit lock.
- How does an upload name its claim? It does not. The job stored at create selects the merge (design decision 4 of concurrent-applies-merge-core).
