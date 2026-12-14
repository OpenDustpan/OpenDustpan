# Reconcile step results and termination

## Boundary

Record the fenced start before permission for a changing command. Reconcile the bound result, masked log closure, exit status and pod termination. Revoke grants on cancel. Allow the interrupt and grace period before bounded foreground deletion by UID. Block on unknown execution. Preserve the final finish record across retries.

Use kubernetes-step-session and kubernetes-step-workspace. Keep launcher-namespace-sweep and launcher-no-step-user-capability-drop checks in force. Test the coordinator and server together.

## Contract

The lead must define durable reconciliation states, time bounds and operator-visible reasons for missing evidence.

The contract is open. Before implementation, list the exact port signatures,
sentinels, wire fields, authorization, error responses and both database
schemas for each interface that changes. The common job read is
`GET /api/dustpan/v1/namespaces/{namespace}/jobs/{id}`.

## Failure handling

Only the constructor of the private type `recoveryBinding` can bind the
claim generation and step index to verified object UIDs. Keep names for
display. A constructor cannot prove that a claim stays live across an
external call. Check the fence again on each write. Use the existing
depguard rules for package boundaries.

- When Kubernetes reports Complete without a matching step end, the server refuses success and records the reason.
- When the pod disappears from the API without termination evidence, the server records the uncertainty and blocks advancement.
- When a prior claim recorded a changing step start, the phase fails even if the earlier step ended.

## ADR check

- ADR 136 with 139 and 305, decision 1 (owner), says “One Job for each claim”.
  RFC 144 conflicts with it. Decision 2 (untagged) keeps “all capabilities
  dropped” and the RuntimeDefault profile.
- ADR 133 with 204, 350 and 386, decision 11 (owner), says “The session lives
  as long as the claim.” A shorter step session needs an owner decision.
  ADR 386 decision 1 (owner) keeps “the job token at the launcher request”.
- ADR 134 with 199, 330 and 414 keeps “Credentials go to the tool step only”
  (decision 7, owner). ADR 414 decision 2 (owner, unchanged) requires that
  “the launcher is process 1 of its PID namespace”. Keep both rules.
- ADR 100 decision 9 (untagged) says “A takeover never repeats a change.”
  Its current rule includes 110, 125, 128, 130, 135, 139, 144, 145, 148,
  190, 213, 258, 263, 286, 299, 304, 314, 353 and 386. Keep the start fence.
- ADR 250 with 382 and 396, decision 3 (untagged), requires “Fail closed and
  record”. Apply it at the cluster adapter, service and HTTP boundary.
