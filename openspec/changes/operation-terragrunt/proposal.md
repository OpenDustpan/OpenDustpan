# Run Terragrunt natively

Related to #4100 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

A team wants the same Terragrunt invocation in CI and on a runner with per-workspace audit history.

## What changes

Pass one argument list to Terragrunt. Keep ordering and partial failure handling in the tool. Bound each backend request to authorised workspace access. Keep the operation reference on writes and avoid any namespace-wide discovery token.

## Impact

Verify milestone 9 with real Terragrunt, OpenTofu and PostgreSQL over TLS. Retire only the discovery-specific parts of the old drafts. Show the outcome and reason in the API and console. Let an operator
check pool availability with `opendustpan runner pools list --namespace acme`.
Link the decision record for a refusal. Keep secret values out of the result.

## ADR check

- ADR 416 (owner), “One invocation” and “One trust domain for user code”, changes ADR 136 with 139 and 305, ADR 134 with 199, 330 and 414, and ADR 414 decision 2. Retain “One Job for each claim” (ADR 136 decision 1, owner).
- ADR 416 decision 4 (owner), “Native Terragrunt only”, supersedes ADR 401 and the discovery path of ADR 304. Preserve ADR 310 state operations.

## Open questions

The backend owner must define the bounded workspace set and token checks for a multi-workspace operation before enabling it.
