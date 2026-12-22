# Reconcile completion and cancellation

## Execution and failure handling

Record the changing start before permission to execute. Reconcile a lost
finish response from durable state after a restart. Never replay a changing
command after that start, even if a takeover follows a successful step.

### Changing command fence

The [December 21 decisions](proposal.md#owner-decisions-on-4843) distinguish
three cases for apply and destroy.

- Before the recorded start, the job fails if the infrastructure fails.
  The server releases the state lock. The job can run again.
- From the recorded start until the signed result arrives, a failure
  makes the server report an unknown outcome, also when the pod is gone. The
  outcome has a reason, for example "end not confirmed". Give context only when
  available. Keep the state lock until a person performs an audited force-unlock.
- After the signed result arrives, keep the recorded result and log any
  cleanup failure. The failure does not change the outcome.

Infrastructure trouble that leaves the pod running, for example a
coordinator restart, a cluster API timeout or a server restart, does not
change the outcome. The signed result ends the
fence. Success still requires the evidence below. The session key of the
operation signs the finish request, as on main.

### Revocation

Revoke the job token and step credentials immediately when the server
confirms that the pod ended. At a cancel, refuse new steps and new credentials
at once. The job token can still write state under its own lock and release that
lock, until the process ends or 5 minutes pass. Another change builds the part
about the cancel. A transient
error when the server or coordinator contacts the cluster never triggers
revocation. The refusal of a token whose lease expired is another rule and
stays. A user cancel alone does not prove that the pod ended
(ADR 427 decision 2).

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

The cancellation contract requires the refusal of new steps and credentials, and
verification of termination, before environment release. Signal the workload, then allow
the pool grace period (default 5 minutes, range 30 seconds to 30 minutes).
Show the effective value in the API. Both limits are valid values. At expiry,
the coordinator deletes the Job in the foreground with the recorded UID of the
Job as a precondition. It gets no permission to delete a pod. The Job stores
the grace at its start.

### Node loss

A plan fails and can run again. End the claim, then release its lock, then
allow a new run.
For apply or destroy, wait up to 15 minutes for the Kubernetes API to
confirm that the recorded pod UID is gone. Keep the no-replay rule after
a recorded start. The wait starts when the lease of the claim expires. Store
the deadline on the job, so a restart or a takeover does not move it. Refuse a
result, a log or a state write that arrives after the lease expired.

For an unknown outcome, keep the state lock and prohibit replay. Show the evidence
present and missing in the jobs API and on the job page. Send a distinct
high-severity event through the webhook, chat and email sinks that carry
`job.failed`. Keep banners on the unit and job pages until a person checks
the infrastructure and performs an audited force-unlock.

## Design rules

Record each automatic action with the server principal and reason. This
includes deletion at grace expiry, a failed plan after node loss, an
unknown outcome and the separate high-severity event.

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

4. **The Job of a claim.** The claim stores the UID of its Job and of its pod.
   The coordinator refuses a Job under the claim name whose owner, UID,
   `parallelism`, `completions` or `backoffLimit` differs, and never deletes it.
   Defense in depth: the delete request has the UID as a precondition, so the
   API server refuses the delete of a foreign Job alone.
5. **The limits of the helper.** The helper has a limit for the number of reads
   and for their total size, and a limit for the rate of refused connections and
   their entries. The checkout volume has a size limit. The contract gives the
   values.
6. **A refusal outside a session.** A refusal before the session opens or after
   it ends has no session. The server writes the entry at the release of the
   claim. When the coordinator cannot release the claim, the server writes the
   entry at the expiry of the lease.
7. **The end of the pod.** When the Kubernetes API confirms the end of the pod,
   the server revokes the job token and the step credentials at once. A failed
   read of the cluster gives no evidence and revokes nothing.

## Contract

This change defines behavior. Before implementation, pin affected port
signatures, status codes, action names, audit fields and storage changes in
this section. Keep new state under the namespace fence. Never wait for a
peer installation. Refuse missing evidence before any side effect.

Test operation-job and both adapters together with real cancellation and coordinator restart.

## ADR check

See the [proposal ADR check](proposal.md#adr-check). ADR 434 changes the
admission check and preserves the termination rule of ADR 427 decision 2.
