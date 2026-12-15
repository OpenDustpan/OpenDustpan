# Run Terragrunt natively

Pass one argument list to Terragrunt. Keep ordering and partial failure handling in the tool. Limit each backend request of a runner operation to the workspace of its unit. Keep the operation reference on writes and add no namespace-wide token.

## Execution and failure handling

Use the native command under the existing workload supervisor. Apply
workspace access checks at each backend request. Never infer entitlement
from a discovered path. A user who needs distinct identities splits the
operations. Verify local and CI behavior separately from runner execution.
The earlier experiment only exercised local state. Require the real backend
test before rollout. Maintain manually authored change orders independently.

The server never parses or evaluates `terragrunt.hcl`. Terragrunt, its
`run_cmd`, its hooks, its `terraform.source` downloads, its `generate` paths,
`get_env`, `--auth-provider-cmd` and its engine downloads run only in the
workload. Egress for a remote source follows the network limits of the pool.

## Design rules

Each rule fails closed. Each refusal writes an audit entry with the outcome
denied, the job, the unit, the workspace and the reason.

1. **One workspace.** The job token of a runner operation is limited to the
   unit of the job (ADR 100 decision 20, ADR 401 decision 3). The backend
   refuses each state read, state write, lock and state operation with that
   token on another workspace. The workspace set comes from the trusted unit
   of the job, never from the repository. A `cloud` block that names another
   workspace does not extend it, also when the starter can write that
   workspace.
2. **The gates of each workspace.** The backend refuses a state write or a
   lock for a workspace whose own gates did not pass for this operation.
   Defense in depth: the job gates check before the dispatch too; the backend
   check stays so that a token that reaches the backend without the gates
   still cannot write.
3. **A multi-workspace operation stays disabled.** The jobs API refuses a
   runner operation of Terragrunt that names more than one workspace.

## Contract

This change defines behavior. Before implementation, pin affected port
signatures, status codes, action names, audit fields and storage changes in
this section. Keep new state under the namespace fence. Never wait for a
peer installation. Refuse missing evidence before any side effect.

Verify the change with real Terragrunt, OpenTofu and PostgreSQL over TLS. Keep the discovery-specific drafts out of the schedule.

## ADR check

See the proposal.
