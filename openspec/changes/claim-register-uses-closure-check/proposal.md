Issue: #4455.

Roadmap: `docs/roadmap.md` milestone 8, work item C3 (the claim model and the strict disjointness rules). Decision: ADR 368 decision 6.

## Why

**Persona: developer.** Two runner jobs apply to one OpenTofu workspace. Job A replaces `aws_instance.web` and updates each instance that reads it. Job B updates `aws_s3_bucket.logs`. The checker of `closure-test-for-replacements` proves the two plans disjoint, but the register route never asks it: on main the route refuses each claim with a replacement (`ErrClaimReplace`) before any check. Job B waits for the whole apply of job A.

The user path this change must make work:

1. **API.** Job A registers an apply claim with `replace: true`. The server reads the stored `plan-display` part of the plan of job A, builds its plan graph, and compares it with the graph of each live apply claim that has a runner job.
2. **API.** Job B registers a disjoint claim. The server accepts both claims.
3. **API.** Job C registers a claim whose plan reads `aws_instance.web.private_ip`. The server answers 409 `claim-overlap` and names the blocking claim and the colliding address.
4. **API.** A claim that the server cannot prove (no stored plan, a plan the decoder refuses, a live claim of the local wrapper that has no plan) gets 409 with the code of `protocol.ErrorClaimClosureUnproven`.
5. **Docs.** The refusal rows of `docs/guides/claims.md` say which reason applies and the one command that helps.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The closure of the replacement reaches a live claim. | 409 `claim-overlap` (a code on main). The answer names the blocking claim ID and the colliding address. Wait for the blocking claim to end, then register again. | `GET /runner/v1/workspaces/{id}/claims` |
| The server cannot prove the closure (no stored plan, an unreadable plan, an unresolved reference, a live claim with no plan). | 409 with the code of `protocol.ErrorClaimClosureUnproven` (a code on main). Nothing is stored. Wait for the live claims to end, then register again. | `GET /runner/v1/workspaces/{id}/claims` |

Evidence for the claims above:

- The route refuses each replacement. Proof: `rg -n 'ErrClaimReplace' pkg/workspace internal/api/runnerapi` shows the check in `Register` and the mapping to `protocol.ErrorClaimClosureUnproven`.
- The register request has `Base`, `Addresses` and `Replace` and no plan field. Proof: `claimRegisterRequest` in the runner API claims handler.
- No code calls `ConflictChecker` from the route. Proof: `rg -n 'ConflictChecker' --type go internal pkg | grep -v _test` shows the port only.

## What Changes

- NEW method `ReadGraph` on the port for stored plans of `pkg/workspace`, which `strict-case-takes-turns` adds. It returns the plan graph of `closure-test-for-replacements` of the plan of a runner job, or an error. The caller treats each error as a conflict.
- NEW adapter in the NEW package `internal/claimplan` (NEW file `internal/claimplan/reader.go`). It opens the `plan-display` part with `ArtifactReads.OpenPlanPart` and decodes it with the decoder of `closure-test-for-replacements`. It reads the plaintext on the server and never logs a value.
- `ClaimRegistry.Register` calls the checker for a claim with `Replace` and a runner job. A claim with `Replace` and no runner job (the local wrapper) stays refused with `ErrClaimReplace`.
- The route keeps the codes on main. A closure conflict answers `claim-overlap`. An unproven closure, a reader error and a checker error answer `protocol.ErrorClaimClosureUnproven`. No new code.
- `docs/guides/claims.md`: the refusal row for a replacement.

Out of scope:

- A plan field in the register request. The server reads the stored plan, so a caller cannot send a graph that hides a reader.
- The checker and the decoder (`closure-test-for-replacements`).
- The merge of uploads (concurrent-applies-merge-core).
- The approval floor of ADR 299 decision 10.

Depends on:

- closure-test-for-replacements (the checker, the plan graph and the decoder of `closure-test-for-replacements`)

## Usability

- A refusal names the blocking claim, the address and the reason, and the docs row names the one command that lists the live claims.
- A person who sees `protocol.ErrorClaimClosureUnproven` for a safe replacement learns from the docs row that the apply takes turns.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The register function and its refusal of each replace action. (`pkg/workspace/claim_register.go:691 (ClaimRegistry.Register)`)
- The mapping of that refusal to the 409 answer. (`internal/api/runnerapi/errors.go:231 (claimRefused)`)
- The reader of stored plan parts. (`pkg/job/artifactreader.go:80 (ArtifactReads.OpenPlanPart)`)
- The plan ID of a phase. (`pkg/job/planparts.go:75 (PlanIDOf)`)

## ADR check

Each quote is copied from the file in `docs/adr/`.

**ADR 368: Concurrent applies: apply claims, the server serial, fences and the closure test** (owner-tagged (all decisions)).

- Decisions that apply: 6 (current).
- Changed by: -. Chain to the end: none.
- Quote: "The closure is complete. When the check cannot prove an edge, the answer is a conflict."
- Effect: Each missing plan and each error is a conflict. The route never answers disjoint without a proof.
- Conflict: none.

**ADR 102: Job plans and logs: parts, chunks, uploads and reads** (not owner-tagged).

- Decisions that apply: 2 (changed).
- Changed by: ADR 190, 194, 210, 220, 299, 307, 353. Chain to the end: ADR 353.
- Quote: "`plan-display` is the readable JSON plan: `tofu show -json` or `pulumi preview --json`."
- Effect: The adapter reads the `plan-display` part only.
- Conflict: none.

**ADR 255: Client-encrypted OpenTofu state stays unread, and the server holds no key for it** (decided under the owner's delegation).

- Decisions that apply: 8 (current).
- Changed by: -. Chain to the end: none.
- Quote: "A runner job of such a unit still uploads the `plan-display` part of its plan (ADR 102), which the runner makes with the key of the team."
- Effect: The plan reaches the server in plain text, as ADR 255 says. The adapter does not read state.
- Conflict: none.

**ADR 250: Defense in depth for security code** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current).
- Effect: The reader, the register service and the handler each refuse hostile input alone, each with its own hostile test.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Where does the plan come from? From the stored plan of the job, not from the request. A caller cannot hide a reader by sending a smaller plan (ADR 368 decision 6, "complete").
- What about a live claim of the local wrapper? It has no runner job and no plan, so it is not provable and the check answers a conflict.
- Which new codes? None. `claim-overlap` and `protocol.ErrorClaimClosureUnproven` are on main.
- Does the claim store a plan graph? No. The server reads the stored plan of each live claim at the time of the check.

Drafted by the PM for milestone 8 from ADR 368 decision 6.
