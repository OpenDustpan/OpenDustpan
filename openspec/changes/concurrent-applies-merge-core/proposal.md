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

This change is the service core of the path: the merge in the workspace service and the job of the version origin on each state version read. Steps 3 to 5 reach the person when concurrent-applies-merge-tfe wires the core to the upload route, maps the errors above and adds the e2e step and the docs page. The work is split so that each task changes one file and one function.

Evidence for the claims above:

- The TFE-compatible API serves state versions and uploads today. Proof: ANY /api/v2/state-versions and ANY /api/v2/state-uploads/{}/{} in the route table of the pack.
- The server checks lock, lineage, and serial again in one fenced transaction at finalize. Proof: ADR 26 decision 7 text in the pack: The finalize step checks the lock ID, the lineage and the serial again, in one SQL transaction, with the namespace fence (ADR 4).
- The pack names no merge test for concurrent applies. Proof: The keywords list of the pack holds only State version with no merge test name.

## What Changes

- **SECURITY.** Key the merge by the job stored at create. The create call already stores the job of the job token as the origin of the pending version. The NEW field `OriginJob` of `codec.StateVersionRow` makes each state version read of both SQL adapters return that job. The NEW method `MergeStateUpload` of the workspace service (the parameters of `Upload`) finds the claim of that job on the workspace through `ListClaims`. A version of a job with a claim takes the merge path: it checks claim liveness in its commit transaction (the existing sentinel `ErrClaimEnded`, also for a claim that ended before the upload), records the touched addresses with `NoteCommitted` after the commit, and answers a retry with the same capability and content with no second merge. Each other version goes to the existing `Upload`. No new migration file and no new table. The liveness check needs one NEW method of the port `StateStore`, `FinalizeStateVersionForClaim` (SQLite, PostgreSQL and storefault), with the NEW query `GetLiveClaimOfStateVersion` in each dialect and the NEW conformance suite `RunClaimFinalize`. A state version with no origin job, written while a live claim of a runner job is on the workspace, is a local run without wrapper and gets `ErrWholeUnitLocked`.
- **SECURITY.** Keep an upload receipt apart from the digest of the stored content. The stored blob of a merged version is the merged state. A retry carries the bytes that the client uploaded. Thus `md5` and `size` of the version cannot check a retry. Two NEW columns of `state_versions`, `received_md5` and `received_size`, hold the MD5 and the size of the bytes of the finalized upload. They go into the baseline file of each dialect. The finalize transaction writes them with `md5` and `size` for each finalized upload. Each state version read returns them (NEW codec row fields `ReceivedMD5` and `ReceivedSize`). The backup carries them. `confirmRetry` compares a retry with the receipt. It refuses each retry of a version with a zero receipt (`ErrUploadDenied`). The read of the stored content keeps its check against `md5` and `size`. The field `StateVersion.Received` (type `UploadReceipt`) comes from a struct-field preflight that lands first.
- Serve workspace state reads under a claim from the base state version named by the claim
- Merge state uploads one resource instance at a time under claim fence
- Commit each merged state version with the next serial in one transaction with compare-and-swap and crash safety
- Refuse overlapping writes, superseded bases (NEW `ErrBaseSuperseded`), instance conflicts (NEW `ErrInstanceConflict`), empty uploads, hostile uploads, and mismatched fences fail-closed
- Hold the whole-unit lock for strict cases (NEW `ErrWholeUnitLocked`): data sources, providers configured from resources, root outputs, client-encrypted state, version or lineage mismatch, and local run without wrapper

Out of scope:

- The TFE-compatible upload route calling the merge, the HTTP answers of the NEW sentinels (409 base-superseded, 409 instance-conflict, 423 whole-unit-locked, 409 claim.ended), the hostile adapter test, the e2e step and the docs page: concurrent-applies-merge-tfe, which depends on this change

- The token claim facts `ref`, `ref_protected` and the event source in the access facts of a state write (ADR 369 decision 2), with the new schema minor version of the access context: a later change
- Parent pointer, base ID and claim ID on each state version (ADR 368 decision 3): concurrent-applies-merge-history-audit, which changes the store
- The touch written in the commit transaction, with a store method that commits the version and the touch together: a later change
- The type `UploadReceipt` and the field `StateVersion.Received` in pkg/workspace/state.go, with the zero value in each existing literal: the struct-field preflight, which this change depends on
- A new migration file, a new table or a new store method for the receipt. The two columns go into the baseline files. The existing finalize query writes them
- History display of the claim of each state version
- Audit entries for merges
- Sealed-value handling for merges
- Claim registration and overlap refusal, covered by two-disjoint-claims
- Guide for the wrapper and explanation of strict cases

Depends on:

- two-disjoint-claims
- the struct-field preflight that adds `UploadReceipt` and `StateVersion.Received` (not a change: a mechanical preflight pull request)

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

- The TFE-compatible API serves state versions through the route ANY /api/v2/state-versions. (`internal/api/tfe/routes.go:243 (Handler.lockRoutes)`)
- The TFE-compatible API serves state uploads through the route ANY /api/v2/state-uploads/{}/{}. (`internal/api/tfe/routes.go:351 (Handler.stateRoutes)`)
- The upload routes `PUT /api/v2/state-uploads/{}/{}` and `PUT /api/v2/json-state-uploads/{}/{}` use the upload scope: the capability in the path is the credential and no authorizer runs. (`internal/api/tfe/routes.go:402 (Handler.stateWriteRoutes)`)
- The create call passes the job of a job token through `workspace.WithJob` to `BeginStateInCollection`. (`internal/api/tfe/state_write.go:231 (Handler.createStateVersion)`)
- The TFE-compatible API serves the current state version of a workspace through ANY /api/v2/workspaces/{}/current-state-version. (`internal/api/tfe/routes.go:243 (Handler.lockRoutes)`)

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
- Effect: This change keeps lineage and fenced finalize checks. Under a live apply claim the server assigns the serial (ADR 368 decision 2).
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

- What belongs in part 1 versus part 2 of the split? Part 1 serves the base named by the claim and merges uploads per instance under fence with atomic serial commit, refuse rules, empty uploads, fail-closed behavior, orphan safety, and strict whole-unit handling. Part 2 records parent pointers, history claim display, audit entries, and sealed-value handling.
- Which ADR decisions govern the merge? ADR 302 decision 2 requires per-instance merge and refusal of overlap. ADR 26 decisions 3 and 7 require lineage and fenced finalize in one transaction. ADR 281 decision 11 bounds each attempt to 30 minutes.
- What do reads without a claim return? Reads without a claim return latest. Reads under a claim return the named base. A pruned or deleted base fails closed with replan.
- What lease and timeout govern a wait? ADR 368 decision 5 for the local wrapper: backoff from 1 to 30 seconds with jitter, a default wait of 30 minutes, `--claim-timeout` from 0 to 6 hours. A runner job does not wait: it turns the refusal into the status blocked (ADR 302 decision 2).
- How does an upload name its claim, when the real OpenTofu CLI sends no Authorization header on the upload PUT and the upload routes use the upload scope? It does not. The create call carries the job token, and the store already records its job with the pending version. At upload the server finds the claim of that job on the workspace through `ListClaims` (design decision 4; PM decision, rule 16; benchmark: S3 presigned-URL pattern, the authenticated call mints a URL bound to the principal and scope, and the URL carries no more authority than the mint). The upload request never selects the path.
- Must the merge store the claim ID and the base ID with the version in this change? No. ADR 368 decision 3 asks for both; concurrent-applies-merge-history-audit stores them with the parent ID, because that change edits the store, the migration and the backup columns. This change keys the merge by the job, which is fixed at create.
- How does a retry of a merged upload match, when the stored blob is the merged state? The version keeps an upload receipt apart from `md5` and `size` of the stored content. The receipt is the MD5 and the size of the request bytes. The server compares a retry with the receipt. It checks a read against the stored digest. A version with no receipt refuses each retry. See design decision 4, Idempotency. PM decision, rule 16. Benchmark: Stripe idempotency keys and the `Content-MD5` check of Amazon S3. This amends the "no column" answer of pull request #4629, which was a PM answer.
- Must the merge call `AddClaimTouch` after a commit? Yes, through `ClaimRegistry.NoteCommitted`, after the commit transaction (design decision 4, Touches).
- Does an upload under an ended claim answer `ErrClaimRequired`? No. The lookup reads ended claims and answers 409 `claim.ended`.
- Which credential names the apply claim on the TFE-compatible path? ADR 369 decision 1 (owner): the actor is the person or principal that a stored trust rule resolves, never the job. The job acts through a short-lived credential bound to the job and its apply claim, and a TFE-compatible request names its apply claim through the job token.
- Can an access limit refuse an upload from an unprotected branch? Yes, after the NEW access facts of ADR 369 decision 2. A branch rule is a condition, never a second identity.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
