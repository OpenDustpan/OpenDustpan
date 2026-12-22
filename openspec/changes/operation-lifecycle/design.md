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
  makes the server report an unknown outcome. Give context only when
  available. Keep the state lock until a person performs an audited force-unlock.
- After the signed result arrives, keep the recorded result and log any
  cleanup failure. The failure does not change the outcome.

Infrastructure trouble that leaves the pod running, for example a
coordinator restart, a cluster API timeout or a server restart, does not
change the outcome. The signed result ends the
fence. Success still requires the evidence below. The signature protocol
remains open ([question 7](proposal.md#open-questions)).

### Revocation

Revoke the job token and step credentials immediately when the server
confirms that the pod ended or when a user cancels the job. A transient
error when the server or coordinator contacts the cluster never triggers
revocation. A user cancel alone does not prove that the pod ended
(ADR 427 decision 2).

The owner decided on 21 December 2026 what a user cancel leaves: "On a user
cancel, new steps and new credentials are refused at once. The job token can
still write state under the lock that the job already holds, and unlock it,
until the process ends or the grace passes. Everything else that the token
could do is refused at once. A confirmed shutdown still revokes everything at
once, and a transient failure to reach a controller never revokes."

The reason: a tool that a cancel stops saves the resources that it made. With no
last write, these resources are not in the state.

The grace of the token is `runner.SessionCancelBound`: the longest grace of a
step and the time for the last report. The setting of the pool (question 2)
replaces it.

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

The cancellation contract requires grant revocation and verification of
termination before environment release. Signal the workload, then allow
the pool grace period (default 5 minutes, range 30 seconds to 30 minutes).
Show the effective value in the API. The owner calls for pod deletion by
UID at expiry. ADR 136 gives the coordinator only get on pods. Its lost
claim path deletes the Job in the foreground. Neither a name nor a Job UID
identifies the pod. See [questions 2, 3 and 10](proposal.md#open-questions)
before specifying deletion, deadlines or the two boundary values.

### Node loss

A plan fails and can run again. The order of recovery steps is open.
For apply or destroy, wait up to 15 minutes for the Kubernetes API to
confirm that the recorded pod UID is gone. Keep the no-replay rule after
a recorded start. The start of the wait, the relation between
the fence and "end not confirmed", and the handling of credentials and
late messages without confirmation still need answers
([questions 1, 4, 6 and 9](proposal.md#open-questions)).

For "end not confirmed", keep the state lock and prohibit replay. Show the evidence
present and missing in the jobs API and on the job page. Send a distinct
high-severity event through the webhook, chat and email sinks that carry
`job.failed`. Keep banners on the unit and job pages until a person checks
the infrastructure and performs an audited force-unlock.

## Design rules

Record each automatic action with the server principal and reason. This
includes deletion at grace expiry, a failed plan after node loss, an
unconfirmed end and the separate high-severity event.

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
