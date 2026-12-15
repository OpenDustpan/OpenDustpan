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

## Contract

This change defines behaviour. Before implementation, pin affected port
signatures, status codes, action names, audit fields and storage changes in
this section. Keep new state under the namespace fence. Never wait for a
peer installation. Refuse missing evidence before any side effect.

Follow-up only. Check ephemeral-units and review-units-for-review-requests including their gates. Do not block ordinary previews.

## ADR check

- ADR 418 decisions 1–4 (owner and owner direction), “Three modes” and “Independent checks”, extends ADR 353 decision 4 and ADR 413 decision 2 (owner). Keep “A write entry never reaches a plan” and ADR 409 decision 1 (owner), “opens no profile” under none.
- ADR 412 with ADR 413 decision 7 (owner) couples sandbox credentials to review-unit apply mode. A new owner decision must permit sandbox reads in a preview-only mode.
