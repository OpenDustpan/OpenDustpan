## Context

`closure-test-for-replacements` adds the checker, the plan graph and the decoder. This change connects them to the register route. A wrong "disjoint" loses state, so this is security code (ADR 250) and each unproven step is a conflict.

## Decisions

1. **The server reads the stored plan.** The port `workspace.ClaimPlans` of strict-case-takes-turns gets a second method, `ReadGraph(ctx, fence namespace.Fence, jobID string) (reviewrequest.PlanGraph, error)`. The adapter in `internal/claimplan` reads the `plan-display` part of the plan of the job and decodes it. The register request keeps its fields.
2. **Where the check runs.** `ClaimRegistry.Register` runs the check inside the same transaction as the claim write, after the read of the live claims, so a claim that ends or starts between the read and the write cannot make the answer stale.
3. **Which claims are compared.** The new claim is compared with each live accepted claim. A live claim with a runner job gives its graph through the port. A live claim of the local wrapper has no plan, so the graph is the zero value, which is not provable. The check is a conflict.
4. **Answers.** A closure conflict answers `claim-overlap` with the blocking claim ID and the first colliding address. Each other result (no stored plan, `tofuplan` refusal, reader error, checker error, a panic that the handler recovers) answers `protocol.ErrorClaimClosureUnproven`. Nothing is stored.
5. **A claim with a replacement and no runner job stays refused** with `ErrClaimReplace`.

## Contract

- NEW method `ReadGraph` on the port `workspace.ClaimPlans` in `pkg/workspace/claimplans.go`. Error: `ErrClaimPlanUnproven`. The conformance suite is `workspacetest.RunClaimPlans`.
- NEW method on the adapter `claimplan.Reader` in `internal/claimplan/claimplan.go`.
- No new route, no new error code, no schema change.

## Structure

The graph comes from the stored plan through one port. A caller cannot pass a graph, so a register request cannot hide a reader.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Adapter (`internal/claimplan`) | Reads the `plan-display` part only, applies the decoder limits, maps each error to a sentinel, never logs a plan value. | `TestReadGraphHostile`: a missing plan, a shredded plan, a 65 MiB part, a part with an unknown format version, a part that the job of another namespace owns. Each gives an error. |
| Domain (`ClaimRegistry.Register`) | Calls the checker inside the write transaction, a zero graph is a conflict, an error is a conflict. | `TestRegisterReplaceHostile`: a reader that errors, a checker that errors, a live claim with no plan, a replace with no runner job. Each stores no claim. |
| HTTP handler | Maps each result to a code from the table; the answer names addresses, never a plan value. | `TestRegisterClaimReplaceHostile`: each case above through the route, and the audit entry of the refusal. |

## Risks

- A live claim of the local wrapper blocks each replacement until it ends. This is the price of failing closed.
