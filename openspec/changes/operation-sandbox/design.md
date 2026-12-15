# Preview proposed settings in a sandbox

Reuse the review unit for a PR that needs isolated state. Mint only a sandbox preview grant. The private sandbox context carries no source credential reference. Keep one fresh environment per invocation. Close the review unit on review closure.

## Execution and failure handling

This extension depends on a change to ADR 413 decision 7. A review unit
in plan-only mode currently has source reads. Its apply mode uses a sandbox
profile and applies automatically. Neither is the proposed experience.
Resolve the sandbox by stable ID and revision. A push invalidates consent,
then creates a fresh environment if eligible. Do not reuse the checkout
or transfer sandbox results to production as an approved plan. A missing
sandbox or revoked flag stops the run. Closing the review ends the isolated
state lifecycle after active work has stopped.

## Design rules

Each rule fails closed. Each refusal writes an audit entry with the outcome
denied.

1. **The flag at dispatch.** The dispatch checks the flag "allowed for
   untrusted previews" of each sandbox entry again, under the fence. If the
   flag was removed after the decision, the dispatch is refused. Defense in
   depth: the credential delivery checks the flag too, so a dispatch that
   skips the check still gets no unflagged entry.
2. **No apply.** A sandbox preview has a token of a plan phase. The backend
   refuses each state write, lock and state operation with it.

## Contract

This change defines behavior. Before implementation, pin affected port
signatures, status codes, action names, audit fields and storage changes in
this section. Keep new state under the namespace fence. Never wait for a
peer installation. Refuse missing evidence before any side effect.

Follow-up only. Check ephemeral-units and review-units-for-review-requests including their gates. Do not block ordinary previews.

## ADR check

See the proposal.
