# 439. The end of an operation that gives no result

Status: accepted · 2026-12-21. Records decisions of the project owner of 18, 19, 21 and 22 December 2026 on the questions of [issue 4843](https://github.com/OpenDustpan/OpenDustpan/issues/4843). It also records answers of the lead of 21 and 22 December 2026. The lead passed on the decisions of the owner that are not on the issue: decisions 11, 12, 16.2 and 16.3.

Changes:

- Changes ADR 416 decision 3: a signed result stays when the logs or the evidence of termination are missing. The decision also gets the outcome of a changing command with no result, and the wait for the end of the pod.
- Changes ADR 134 decision 9: one grace, a setting of the runner pool, replaces the values of 10 minutes and 10 seconds.
- Changes ADR 131 decision 9: the grace of the runner pool replaces the values of 10 minutes and 10 seconds.
- Changes ADR 101 decision 13: the grace of the runner pool replaces the values of 10 minutes and 10 seconds.
- Changes ADR 133 decision 11: after the lease of the claim, the job session can still send one signed finish until the stored deadline.
- Changes ADR 100 decision 7: a job of a changing command with no result ends with the outcome unknown.
- Changes ADR 100 decision 9: after a recorded changing start with no result, the outcome is unknown and not failed.
- Changes ADR 100 decision 14: `job.reconcile` gives the outcome unknown in the same case.
- Changes ADR 28 decision 6: the release of an unknown outcome, or of a result after the lease, through the cancel route needs `unit:write-forced`.
- Changes ADR 20 decision 2: an unknown outcome or a result after the lease needs more than the right to update the stack.
- Extends ADR 136 decision 6: the coordinator names the UID of the Job when it deletes the Job.

Changed by:

- ADR 474 extends decisions 1 and 16: a stored hold on the unit is the fence, and a restore keeps it and its release.
- ADR 481 changes decisions 1 and 16: a signed finish cannot clear a hold for a missing final state. A person reconciles the resources before release.
- ADR 459 changes decision 6: a restore ends the lease of the claim and does not wait for evidence of the end. This applies with or without force.
- ADR 459 changes decision 15: a missing job page needs a minimal durable record outside the replaced rows. The warning, the alert and the audit trail stay also when the unit is missing.
- ADR 459 changes decision 16: the server refuses pre-swap signed writes after the swap. It records verified late outcome metadata without a change to the restored history. It keeps an accepted recovery artifact under its original authorization boundary.

## Context

ADR 416 decision 3 asks for a recorded result, closed logs and evidence of
termination. It does not say what a job shows when the result never arrives.
A node can disappear while an apply runs. Then nobody knows if the provider
made the change.

## Decision

An item with the tag "(owner)" is a decision of the project owner. An item with
the tag "(lead)" is an answer of the lead of 21 or 22 December 2026.

1. **The fence (owner, 21 December 2026).** The fence of an apply or a destroy
   starts at its recorded start. It ends when the signed result arrives. A
   failure inside the fence gives an unknown outcome. The state lock stays until
   a person examines the infrastructure and releases the lock with an audited
   force-unlock. The server never starts the command again. Decision 16
   gives the rule for a signed result that arrives after the lease of the claim.
2. **One outcome (lead).** The job has one outcome for this case: unknown. "End
   not confirmed" is a reason of it and not a second outcome. The outcome is
   the same when the pod does not exist now.
3. **A failure after the result (owner, 21 December 2026).** "A failure after
   the signed result arrives: the job keeps its recorded result." This includes
   a failure of the cleanup. The lead applies it to the logs too. The server
   records the failure. The job shows that its logs are incomplete, so that nobody reads a short log
   as the whole log.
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
   grace: "a grace of 5 minutes by default (a pool setting,
   30 s to 30 min, effective value in the API)".
10. **The limits of that range (lead).** Exactly 30 seconds and exactly
    30 minutes are valid values. The Job stores the grace at its start, so a
    later change of the pool has no effect on a pod that runs. The wait after
    a timeout of a step uses the same value, for each kind of step. A step that
    ends sooner ends the wait at once. The claim ends at the grace plus 2
    minutes.
11. **The deletion (owner, 21 December 2026).** The coordinator deletes the Job
    in the foreground, with the UID of the Job as a precondition. It gets no
    permission to delete a pod.
12. **The job token during a cancel (owner, 21 December 2026).** The server
    refuses new steps and new credentials at once. The job token can still write
    state under its own lock and release that lock, until the process ends or
    the grace of decision 9 ends (lead: the owner named 5 minutes, which is the
    default of that grace).
    This replaces the earlier text of the owner of the same day, which revoked
    the token at once at a cancel.
13. **The revocation (owner, 21 December 2026).** The server revokes the job
    token and the credentials of the step at once when it confirms that the pod
    ended. An error of the contact with the cluster never causes a revocation.
14. **An expired lease (lead).** The refusal of a token whose lease expired is not
    a revocation of decision 13, and it stays.
15. **The alert (owner, 19 December 2026).** The server sends a separate event
    with a high severity through the notification sinks. The page of the unit and
    the page of the job show a banner until the audited force-unlock.
16. **A result of an apply or a destroy after the lease.**
    1. (lead) The server accepts the signed result until the deadline of decision
       6, if the result belongs to the claim that started the step and no other
       runner took the claim.
    2. (owner, 22 December 2026) The server records this result, but the state
       lock stays held until a person examines the infrastructure and releases
       it.
    3. (owner, 22 December 2026) The release is the audited force-unlock with
       `unit:write-forced`, and the job gets the alert and the banners of decision 15.
    4. (lead) The job shows why the lock is held: the job, the time of the result,
       and each state write that the server refused, with its time.
    5. (lead) A result that arrives after the force-unlock changes nothing. The
       server writes an audit entry on the job, "result arrived after the
       force-unlock", with the outcome that the result reported.

    By decision 3, the job keeps the outcome that an accepted late result reports.

    The reason: the apply can lose its last state write after the lease expired.
17. **Who releases the lock (lead).** The release of the lock of an unknown
    outcome or of a result after the lease needs `unit:write-forced`, for OpenTofu
    and for Pulumi. The cancel
    of a Pulumi update that runs normally keeps `unit:write`.

## Consequences

- An apply whose node disappeared after a complete change still shows an unknown
  outcome. A person must examine the infrastructure.
- An apply gets 5 minutes after the signal, and not 10. A team whose tool
  needs more time to write its state sets a longer grace on the pool. A plan
  gets 5 minutes, and not 10 seconds.
- A Job that another principal made under the same name has another UID, so the
  precondition refuses its deletion.
- Kubernetes deletes the pod of a deleted Job through its owner reference. The coordinator
  keeps the permissions of ADR 136 decision 4.
