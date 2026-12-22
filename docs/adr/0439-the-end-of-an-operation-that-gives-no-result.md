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

An item with the tag "(owner)" is a decision of the project owner. An item with
the tag "(lead)" is an answer of the lead of 21 December 2026.

1. **The fence (owner, 21 December 2026).** The fence of an apply or a destroy
   starts at its recorded start. It ends when the signed result arrives. A
   failure inside the fence gives an unknown outcome. The state lock stays until
   a person examines the infrastructure and releases the lock with an audited
   force-unlock. The server never starts the command again.
2. **One outcome (lead).** The job has one outcome for this case: unknown. "End
   not confirmed" is a reason of it and not a second outcome. The outcome is
   the same when the pod does not exist now.
3. **A failure of the cleanup (owner, 21 December 2026).** A failure of the
   cleanup after the signed result does not change the outcome. The server
   records the failure.
4. **The evidence of the end (owner, 18 December 2026).** The Kubernetes API
   confirms that every container of the pod terminated, also an added sidecar,
   or that the pod with the recorded UID does not exist.
5. **The wait after the loss of a node (owner, 19 December 2026).** For an apply
   or a destroy, the server waits at most 15 minutes for the evidence of
   decision 4.
6. **The start of the wait (lead).** The wait starts when the lease of the claim
   expires. The server stores the deadline on the job, so a restart or a
   takeover does not move it. The same limit applies when the node disappears
   during a cancel.
7. **A plan on a lost node (owner, 19 December 2026).** The plan fails and can
   run again.
8. **The order after that plan (lead).** The server first ends the claim, then
   releases the lock of the claim, and then allows a new run.
9. **The grace of a cancel (owner, 19 December 2026).** The runner pool sets the
   grace. The default is 5 minutes. The range is 30 seconds to 30 minutes. The
   API shows the effective value.
10. **The limits of that range (lead).** Exactly 30 seconds and exactly
    30 minutes are valid values. The Job stores the grace at its start, so a
    later change of the pool has no effect on a pod that runs.
11. **The deletion (owner, 21 December 2026).** The coordinator deletes the Job
    in the foreground, with the UID of the Job as a precondition. It gets no
    permission to delete a pod.
12. **The job token during a cancel (owner, 21 December 2026).** The server
    refuses new steps and new credentials at once. The job token can still write
    state under its own lock and release that lock, until the process ends or
    5 minutes pass.
13. **A transient error (owner, 21 December 2026).** An error of the contact with
    the cluster never causes a revocation.
14. **An expired lease (lead).** The refusal of a token whose lease expired is not
    a revocation of decision 13, and it stays.
15. **The alert (owner, 19 December 2026).** The server sends a separate event
    with a high severity through the notification sinks. The page of the unit and
    the page of the job show a banner until the audited force-unlock.

## Consequences

- An apply whose node disappeared after a complete change still shows an unknown
  outcome. A person must examine the infrastructure.
- A Job that another principal made under the same name has another UID, so the
  precondition refuses its deletion.
- Kubernetes deletes the pod of a deleted Job through its owner reference. The coordinator
  keeps the permissions of ADR 136 decision 4.
