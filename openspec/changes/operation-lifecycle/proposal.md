# Reconcile completion and cancellation

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

Omar is an on-call operator. After a node loss he must tell a completed apply
from a lost connection, and he must never repeat a change by accident.

1. **API.** `GET /api/dustpan/v1/namespaces/acme/jobs/{job_id}` shows the
   outcome and its evidence: the result, the log closure and the termination
   of each container. An unknown outcome with the reason "end not confirmed" shows "The termination of the
   workload is not confirmed. The operation is not replayed. Run GET
   /api/dustpan/v1/namespaces/acme/jobs/{job_id} to see the evidence."
2. **API.** He cancels with the jobs API. The call needs `job:cancel`. A
   caller without it gets 403 and an audit entry with the outcome denied.
3. **CLI.** He checks the pool with
   `opendustpan runner pools list --namespace acme`.
4. **Docs page.** `docs/guides/runners.md` gets a section "The end of an
   operation" with each outcome, each refusal and the command that helps.
5. **Console.** The job page shows the same outcome and evidence as the API.

## What changes

Extend the evidence available from runner.Cluster.JobEnded. Construct a private completion record only for the bound claim and pod, from an authenticated result that no termination evidence contradicts. The record keeps the state of the logs and of the evidence, and incomplete logs do not change the outcome. Separate helper health from tool status. Store a changing start before permission to execute. Reconcile from durable records after a restart. Accept a result message only when it is authenticated for the bound claim and pod UID, and only once.

## Owner decisions on #4843

- [December 18](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7856801950).
  The Kubernetes API must confirm that every container terminated or that
  the pod with the recorded UID is gone. This includes added sidecars.
- [December 19, question 1](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871684478).
  On cancel, signal the workload and wait for the pool grace period before
  deletion by UID. The default is 5 minutes. The range is 30 seconds to
  30 minutes. The API shows the effective value. After node loss, a plan
  fails and can run again. For apply or destroy, wait up to 15 minutes
  for confirmation that the pod with that UID is gone. The owner then says,
  'Then the job ends as "end not confirmed"'. That outcome keeps the state
  lock and bars replay. ADR 439 makes it a reason of the unknown outcome.
- [December 19, alert](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871766294).
  Send a separate high-severity event through the existing notification
  sinks. Keep a banner on both the unit and job pages until a person checks
  the infrastructure and releases the lock with an audited force-unlock.
- [December 21, item 2](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7911121388).
  The fence starts at the recorded start of apply or destroy and ends
  when its signed result arrives. A failure inside it leaves the outcome
  unknown and the state lock held until an audited force-unlock. See
  [failure handling](design.md#changing-command-fence) for failures
  outside the fence and outages that leave the pod running.
- [December 21, item 3](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7911121388).
  The server immediately revokes the job token and step credentials
  when it confirms that the pod ended or when a user cancels the job.
  A transient cluster contact error never triggers revocation.
  A later answer of the same day changes the part about a cancel: the job
  token can still write state under its own lock and release it, until the
  process ends or the grace of the pool ends (ADR 439 decision 12).

## Impact

Test operation-job and both adapters together with real cancellation and
coordinator restart. Show the outcome and reason in the API and console. Link
the decision record for a refusal. Keep secret values out of the result.

## ADR check

- ADR 416 decision 3 (owner): "The server requires the recorded result, closed logs and consistent termination evidence. A helper exit of zero alone cannot prove success." and "Never replay a changing command after a recorded start." Changed by: ADR 427 extends decision 3, ADR 429 extends decision 4, ADR 439 changes decision 3. Current rule: this ADR, with ADR 427, 429, 439.
- ADR 427 decisions 1 and 2 (owner): "The handoff is a Unix socket" and "The server counts a workload as ended only when the API server reports that each container of the pod terminated, or that the pod with the recorded UID does not exist." Changed by: ADR 434 changes decision 4. Current rule: this ADR, with ADR 434.
- ADR 434 decision 3 (untagged): "A container that the cluster adds counts for the evidence of termination (ADR 427 decision 2)." Changed by: none. Current rule: this ADR.
- ADR 136 decision 1 (owner): "One Job for each claim",
  "`activeDeadlineSeconds` and `terminationGracePeriodSeconds` from the
  limits of the launcher". Decisions 2, 4 and 6 (untagged): "The coordinator
  fills a pod template of the team", "delete on Jobs, get on pods", "It needs no
  other permission." and "When the heartbeat answer lists a claim as lost, the
  coordinator deletes its Job in the foreground." Changed by: ADR 139, ADR 305, ADR 416 changes decisions 2 and 5, ADR 439 extends decision 6. Current rule: this ADR, with ADR 139, 305, 416, 439.
- ADR 134 decision 9 (owner): "After the grace period, 10 minutes for a step that changes resources and 10 seconds for any other step, it sends `SIGKILL` to the group." Changed by: ADR 199, ADR 330, ADR 414 extends decision 9, ADR 416, ADR 439 changes decision 9. Current rule: this ADR, with ADR 199, 330, 414, 416 and 439.
- ADR 239 decision 1 (untagged): "A force-unlock needs `unit:write-forced` on the workspace unit, on the TFE-compatible API and on the http backend." Changed by: none. Current rule: this ADR.
- ADR 100 decision 9 (untagged): "A takeover never repeats a change". Decision 7 lists the end states of a job, and decision 14 gives the rule of `job.reconcile`. Changed by: ADR 439 changes decisions 7, 9 and 14: the outcome is unknown and not failed. Current rule: this ADR, with ADR 110, 125, 128, 130, 135, 139, 144, 145, 148, 190, 213, 258, 263, 286, 299, 304, 314, 353, 386, 428, 439. The rule that a change is never repeated stays.
- ADR 131 decision 9 (owner): "The grace period is 10 minutes for a step that changes resources and 10 seconds for other steps". Changed by: ADR 439 changes decision 9. Current rule: this ADR, with ADR 139, 439.
- ADR 101 decision 13 (untagged): "The grace period is 10 minutes for a step that changes resources, and 10 seconds for other steps." Changed by: ADR 439 changes decision 13. Current rule: this ADR, with ADR 110, 130, 131, 133, 134, 164, 300, 438, 439.
- ADR 133 decision 11 (owner): "The session lives as long as the claim." Changed by: ADR 439 changes decision 11: one signed finish until the stored deadline. Current rule: this ADR, with ADR 204, 350, 386, 439.
- ADR 28 decision 6 and ADR 20 decision 2 (untagged): the cancel route needs `unit:write`. Changed by: ADR 439 changes both for an unknown outcome. Current rule: ADR 28 with ADR 41, 151, 153, 210, 239 and 439, and ADR 20 with ADR 24, 28, 37, 43, 151, 213 and 439.

## Independent review

[Claude Code reviewed the decision text at ac6774da2](https://github.com/OpenDustpan/OpenDustpan/pull/5485#issuecomment-7900997862).
The table below gives the answer to each finding. The answers of
21 December 2026 are in ADR 439.

## Open questions

1. **A late result over an old state.** After the lease expires, the server
   refuses a state write but accepts the signed result. An apply can change
   the infrastructure, lose its last state write, and then report a result. The
   lock is then free and the stored state is old. The server does not always
   see the lost write, because the node can be cut off. Proposed answer: a
   result after the lease is recorded, but it does not release the state lock. A
   person releases it. That changes ADR 439 decisions 1 and 16. Decides: the
   project owner.

The table gives the questions that have an answer.

| Question | Answer |
| --- | --- |
| 1. "End not confirmed" and an unknown outcome | One outcome, unknown. "End not confirmed" is a reason of it. It applies also when the pod is gone. A signed result that arrived keeps its outcome when the cleanup or the logs fail after it, and the job then shows that its logs are incomplete (ADR 439 decisions 1 to 3). |
| 2. Node loss during the grace of a cancel | The same limit of 15 minutes and the same outcome (ADR 439 decision 6). |
| 3. Who deletes the pod | The coordinator deletes the Job in the foreground with the UID of the Job as a precondition. It gets no permission to delete a pod (ADR 439 decision 11). The Job stores the grace of the pool at its start (lead), so a later change of the pool has no effect on a pod that runs. |
| 4. Tokens and late messages after a node loss | The refusal of a token whose lease expired stays, and it is not a revocation (ADR 439 decision 14). A log or a state write that arrives after the lease expired is refused with a denied audit entry. The signed result is accepted until the stored deadline, if it belongs to the claim that started the step and no other runner took the claim (ADR 439 decision 16). A force-unlock before the result ends that acceptance, because the lock of the claim does not exist then. |
| 5. The pod UID and the limits of the helper | This change owns them (lead). The change that creates the pod for a claim records the UID of the Job and of the pod on the claim. The coordinator refuses a Job under the claim name with another owner, another UID, or other values of `parallelism`, `completions` and `backoffLimit`. The design rules 4 to 6 give the limits of the helper and the entry of a refusal outside a session. |
| 6. The start of the wait | The wait starts when the lease of the claim expires. The server stores the deadline on the job (ADR 439 decision 6). |
| 7. The authentication of the result | Main has the protocol: the session key of the operation signs the finish request, and the server binds the key to the operation and the claim token. The server accepts one finish. This change adds the recorded pod UID to that binding. |
| 8. The release of the lock | OpenTofu: the force-unlock with `unit:write-forced` (ADR 239). Pulumi: the cancel of the update. Main asks for `unit:write` and writes only a log line for it. This change adds the audit entry, and asks for `unit:write-forced` when the outcome is unknown (ADR 439 decision 17). The audited event of each tool clears both banners. |
| 9. The order after a failed plan | End the claim, release its lock, then allow a new run (ADR 439 decision 8). |
| 10. The limits of the grace | Exactly 30 seconds and exactly 30 minutes are valid. The grace replaces both values of ADR 134 decision 9, and the claim ends at the grace plus 2 minutes (ADR 439 decisions 9 and 10). |

## Out of scope

The refusal of new steps and new credentials at a cancel, and the limit of the job
token after it (ADR 439 decision 12). No change exists yet; issue #4843 tracks
it. This change keeps
the scenario "Cancellation refused" and the deletion of the Job.
