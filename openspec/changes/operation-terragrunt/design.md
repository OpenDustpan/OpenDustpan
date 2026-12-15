# Run Terragrunt natively

Pass one argument list to Terragrunt. Keep ordering and partial failure handling in the tool. Bound each backend request to authorised workspace access. Keep the operation reference on writes and avoid any namespace-wide discovery token.

## Execution and failure handling

Use the native command under the existing workload supervisor. Apply
workspace access checks at each backend request. Never infer entitlement
from a discovered path. A user who needs distinct identities splits the
operations. Verify local and CI behaviour separately from runner execution.
The earlier experiment only exercised local state. Require the real backend
test before rollout. Maintain manually authored change orders independently.

## Contract

This change defines behaviour. Before implementation, pin affected port
signatures, status codes, action names, audit fields and storage changes in
this section. Keep new state under the namespace fence. Never wait for a
peer installation. Refuse missing evidence before any side effect.

Verify milestone 9 with real Terragrunt, OpenTofu and PostgreSQL over TLS. Retire only the discovery-specific parts of the old drafts.

## ADR check

- ADR 416 (owner), “One invocation” and “One trust domain for user code”, changes ADR 136 with 139 and 305, ADR 134 with 199, 330 and 414, and ADR 414 decision 2. Retain “One Job for each claim” (ADR 136 decision 1, owner).
- ADR 416 decision 4 (owner), “Native Terragrunt only”, supersedes ADR 401 and the discovery path of ADR 304. Preserve ADR 310 state operations.
