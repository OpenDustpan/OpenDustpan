# Reconcile completion and cancellation

## Execution and failure handling

Record the changing start before permission to execute. Reconcile a lost
finish response from durable state after a restart. Never replay a changing
command after that start, even if a takeover follows a successful step.

### Termination evidence

The current `runner.Cluster.JobEnded` reports the status of a Job by name.
For the bound claim, require the Kubernetes API to confirm either that every
container in the recorded pod terminated or that the recorded pod UID is
gone. Count added containers, including init containers and sidecars, even
when the admission check ignores them. A running sidecar blocks the first
form of proof. A failed read, a delete request, a Job condition or a
workload report alone proves neither.

Pod absence satisfies the termination check. It cannot prove that provider
writes stopped on a partitioned node. Require the authenticated result,
closed logs and consistent evidence for success. Report a tool failure even
if the helper exits zero.

### Cancellation

Revoke grants and send the stop signal. Allow the pool grace period
(default 5 minutes, inclusive range 30 seconds to 30 minutes). Show the
effective value in the API. If the pod remains at expiry, delete it with
the recorded UID as a precondition. Never delete a replacement by name.
Verify termination before releasing the environment.

### Node loss

A plan fails and can run again. After the recorded start of an apply or
destroy, wait up to 15 minutes from node loss for the Kubernetes API to
confirm that the recorded pod UID is gone. On confirmation, reconcile the
remaining evidence. A restart or takeover must preserve the deadline.

If confirmation is missing at the deadline, end the job as "end not
confirmed". Keep the state lock and prohibit replay. Show the evidence
present and missing in the jobs API and on the job page. Send a distinct
high-severity event through the webhook, chat and email sinks that carry
`job.failed`. Keep banners on the unit and job pages until a person checks
the infrastructure and performs an audited force-unlock.

## Design rules

Each rule fails closed. Each refusal writes an audit entry with the outcome
denied, the claim, the pod UID and the reason.

1. **The completion record.** Only the constructor of the unexported type
   `completionRecord` makes one. It takes the bound claim, the bound pod UID,
   the authenticated result, the log closure and the termination evidence,
   and refuses when one is missing or when they disagree.
2. **The result message.** The server accepts a result only when it is
   authenticated for the bound claim and the bound pod UID, and only once. A
   forged message, a replayed message, or a result for another claim or
   another pod UID is refused. Defense in depth: the constructor of
   `completionRecord` compares the claim and the pod UID again, so a caller
   that skips the message check still cannot make a record for another pod.
3. **No replay.** After a recorded changing start, a takeover never starts
   the command again. The server refuses a replay and writes a denied audit
   entry.

## Contract

This change defines behavior. Before implementation, pin affected port
signatures, status codes, action names, audit fields and storage changes in
this section. Keep new state under the namespace fence. Never wait for a
peer installation. Refuse missing evidence before any side effect.

Test operation-job and both adapters together with real cancellation and coordinator restart.

## ADR check

See the [proposal ADR check](proposal.md#adr-check). ADR 434 changes the
admission check and preserves the termination rule of ADR 427 decision 2.
