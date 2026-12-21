# 439. The end of an operation that gives no result

Status: accepted · 2026-12-21. Records decisions of the project owner of 18, 19 and 21 December 2026 on [issue 4843](https://github.com/OpenDustpan/OpenDustpan/issues/4843). It also records answers of the lead of 21 December 2026.

Changes:

- Extends ADR 416 decision 3: the outcome of a changing command with no result, and the wait for the end of the pod.
- Extends ADR 136 decision 6: the coordinator names the UID of the Job when it deletes the Job.

## Context

ADR 416 decision 3 asks for a recorded result, closed logs and evidence of
termination. It does not say what a job shows when the result never arrives.
A node can disappear while an apply runs. Then nobody knows if the provider
made the change.

## Decision

1. **One outcome (owner, 19 and 21 December 2026).** The fence of an apply or a
   destroy starts at its recorded start. It ends when the signed result
   arrives. When the result is missing inside the fence, the outcome of the job
   is unknown. This is also true when the pod does not exist now.
   - The state lock stays. A person examines the infrastructure and releases
     the lock with an audited force-unlock.
   - The server never starts the command again.
   - "End not confirmed" is a reason of the unknown outcome. It is not a second
     outcome.
2. **A result that arrived stays (owner, 21 December 2026).** A failure of the
   cleanup or of the logs after the signed result does not change the outcome.
   The server records the failure.
3. **The wait after the loss of a node.** The owner set the limit of 15 minutes
   on 19 December 2026. The wait starts when the lease of the claim expires.
   The server stores the deadline on the job, so a restart or a takeover does
   not move it. The same limit applies when the node disappears during a cancel.
4. **A plan on a lost node (owner, 19 December 2026).** The plan fails and can
   run again. The server first ends the claim, then releases the lock of the
   claim, and then allows a new run.
5. **The grace of a cancel (owner, 19 December 2026).** The runner pool sets the
   grace. The default is 5 minutes. The range is 30 seconds to 30 minutes, and
   both limits are inside the range. The API shows the effective value.
6. **The deletion (owner, 21 December 2026).** The coordinator deletes the Job
   in the foreground, with the UID of the Job as a precondition. It gets no
   permission to delete a pod.
7. **The job token during a cancel (owner, 21 December 2026).** The server
   refuses new steps and new credentials at once. The job token can still write
   state under its own lock and release that lock, until the process ends or
   5 minutes pass.
8. **An expired lease is not a revocation.** ADR 416 and the decision of
   21 December 2026 bar a revocation because of a transient error. The refusal
   of a token whose lease expired is another rule, and it stays.
9. **The alert (owner, 19 December 2026).** The server sends a separate event
   with a high severity through the notification sinks. The page of the unit and
   the page of the job show a banner until the audited force-unlock.

## Consequences

- An apply whose node disappeared after a complete change still shows an unknown
  outcome. A person must examine the infrastructure.
- A Job that another principal made under the same name has another UID, so the
  precondition refuses its deletion.
- Kubernetes deletes the pod of a deleted Job through its owner reference. The coordinator
  keeps the permissions of ADR 136 decision 4.
