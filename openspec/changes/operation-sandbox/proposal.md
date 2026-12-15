# Preview proposed settings in a sandbox

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

A reviewer wants to test an image without exposing production credentials or starting an apply.

## What changes

Reuse the review unit for a PR that needs isolated state. Mint only a sandbox preview grant. The private sandbox context carries no source credential reference. Keep one fresh environment per invocation. Close the review unit on review closure.

## Impact

Follow-up only. Check ephemeral-units and review-units-for-review-requests including their gates. Do not block ordinary previews. Show the outcome and reason in the API and console. Let an operator
check pool availability with `opendustpan runner pools list --namespace acme`.
Link the decision record for a refusal. Keep secret values out of the result.

## ADR check

- ADR 418 decisions 1–4 (owner and owner direction), “Three modes” and “Independent checks”, extends ADR 353 decision 4 and ADR 413 decision 2 (owner). Keep “A write entry never reaches a plan” and ADR 409 decision 1 (owner), “opens no profile” under none.
- ADR 412 with ADR 413 decision 7 (owner) couples sandbox credentials to review-unit apply mode. A new owner decision must permit sandbox reads in a preview-only mode.

## Open questions

The owner must approve a sandbox-only read mode and decide whether stateless tests need a review unit.
