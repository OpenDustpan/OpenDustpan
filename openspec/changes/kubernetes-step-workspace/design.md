# Keep a checkout across step pods

## Boundary

Allocate one PVC per claim with a stable UID. Mount the checkout only. Use fresh memory and temporary volumes for credentials and home. Treat files as input from an earlier step. Restrict the storage class and require deletion of the backing volume. ReadWriteOnce permits two pods on one node. Use the start fence even with ReadWriteOncePod.

Use the claim and step identity in kubernetes-step-jobs. Verify deletion with kubernetes-step-recovery. Keep approved artifacts on the existing transfer path across phases.

## Contract

The operator needs the PVC UID, capacity, storage class and cleanup outcome. The lead must define the storage policy and status fields.

The contract is open. Before implementation, list the exact port signatures,
sentinels, wire fields, authorization, error responses and both database
schemas for each interface that changes. The common job read is
`GET /api/dustpan/v1/namespaces/{namespace}/jobs/{id}`.

## Failure handling

Only the constructor of the private type `workspaceBinding` can bind the
claim generation and step index to verified object UIDs. Keep names for
display. A constructor cannot prove that a claim stays live across an
external call. Check the fence again on each write. Use the existing
depguard rules for package boundaries.

- When the next pod opens the checkout as the same non-root user, it can read the prior tool output.
- When a new claim can restart the phase, the coordinator assigns a new PVC UID.
- When the storage provider refuses deletion, the operator sees the retained UID and reason.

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
