# Schedule one Kubernetes Job per step

## Boundary

Keep the phase operation and claim. Store one creation intent per step before the cluster call. Only a verified Job UID and pod UID can enter the active state. A name resolves a lost create response but cannot authorize a replacement. Give a sweep its existing path.

The mode stays disabled until kubernetes-step-workspace, kubernetes-step-session and kubernetes-step-recovery pass their checks. Coordinate the cluster adapter in OpenDustpan/dustpan-runner. Keep the existing launcher-coordinator-step-user flags out of Kubernetes.

## Contract

A job read must show the effective mode, step index, Job UID, pod UID and start delay. The owner must decide the pool setting and API representation.

The contract is open. Before implementation, list the exact port signatures,
sentinels, wire fields, authorization, error responses and both database
schemas for each interface that changes. The common job read is
`GET /api/dustpan/v1/namespaces/{namespace}/jobs/{id}`.

## Failure handling

Only the constructor of the private type `jobsBinding` can bind the
claim generation and step index to verified object UIDs. Keep names for
display. A constructor cannot prove that a claim stays live across an
external call. Check the fence again on each write. Use the existing
depguard rules for package boundaries.

- When a claim has two steps and the first pod is running, only the first Job exists.
- When the API loses the create response and a different Job has the same name, the coordinator refuses adoption and records the UID mismatch.
- When admission adds a capability or changes the service account, the coordinator refuses the pod and records the field.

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
