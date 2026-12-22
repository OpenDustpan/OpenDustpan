# Reconcile completion and cancellation

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

Omar is an on-call operator. After a node loss he must tell a completed apply
from a lost connection, and he must never repeat a change by accident.

1. **API.** `GET /api/dustpan/v1/namespaces/acme/jobs/{job_id}` shows the
   outcome and its evidence: the result, the log closure and the termination
   of each container. The outcome "end not confirmed" shows "The termination of the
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

Extend the evidence available from runner.Cluster.JobEnded. Construct a private completion record only for the bound claim and pod after log closure, result and termination agree. Separate helper health from tool status. Store a changing start before permission to execute. Reconcile from durable records after a restart. Accept a result message only when it is authenticated for the bound claim and pod UID, and only once.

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
  lock and bars replay. See question 1 for the scope of "Then".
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

## Impact

Test operation-job and both adapters together with real cancellation and
coordinator restart. Show the outcome and reason in the API and console. Link
the decision record for a refusal. Keep secret values out of the result.

## ADR check

- ADR 416 decision 3 (owner): "The server requires the recorded result, closed logs and consistent termination evidence. A helper exit of zero alone cannot prove success." and "Never replay a changing command after a recorded start." Changed by: ADR 427 extends decision 3, ADR 429 extends decision 4. Current rule: this ADR, with ADR 427, 429.
- ADR 427 decisions 1 and 2 (owner): "The handoff is a Unix socket" and "The server counts a workload as ended only when the API server reports that each container of the pod terminated, or that the pod with the recorded UID does not exist." Changed by: ADR 434 changes decision 4. Current rule: this ADR, with ADR 434.
- ADR 434 decision 3 (untagged): "A container that the cluster adds counts for the evidence of termination (ADR 427 decision 2)." Changed by: none. Current rule: this ADR.
- ADR 136 decision 1 (owner): "One Job for each claim",
  "`activeDeadlineSeconds` and `terminationGracePeriodSeconds` from the
  limits of the launcher". Decisions 2, 4 and 6 (untagged): "The coordinator
  fills a pod template of the team", "delete on Jobs, get on pods", "It needs no
  other permission." and "When the heartbeat answer lists a claim as lost, the
  coordinator deletes its Job in the foreground." Changed by: ADR 139, ADR 305, ADR 416 changes decisions 2 and 5. Current rule: this ADR, with ADR 139, 305, 416.
- ADR 239 decision 1 (untagged): "A force-unlock needs `unit:write-forced` on the workspace unit, on the TFE-compatible API and on the http backend." Changed by: none. Current rule: this ADR.
- ADR 100 decision 9 (untagged): "A takeover never repeats a change". Changed by: no item of the list names decision 9 (`awk '/^Changed by:/,/^## /' docs/adr/0100-*.md | grep "decision 9"` gives no output); ADR 125, 130, 145, 286 and 314 change ADR 100 with no decision number, and none of them is about a takeover. Current rule: this ADR, with ADR 110, 125, 128, 130, 135, 139, 144, 145, 148, 190, 213, 258, 263, 286, 299, 304, 314, 353, 386. It stays in force under ADR 416.

## Independent review

[Claude Code reviewed the decision text at ac6774da2](https://github.com/OpenDustpan/OpenDustpan/pull/5485#issuecomment-7900997862).
Findings 1–5 block the contract. Questions 1–6, 8–10 below track the
corresponding findings. For finding 7, the design now requires a record
of each automatic action under the "No magic" rule in `AGENTS.md`.
For finding 11, the list starts at 1 again. The lead must check the
answers against the revised contract and record independent review of
the remaining decisions before closing task 0.1.

## Open questions

The lead proposes answers. The project owner decides each question.

1. How does "end not confirmed" relate to an unknown outcome inside
   the fence? Does "end not confirmed" apply after confirmed UID absence too, or
   only if confirmation is missing at 15 minutes? For each case, how do
   the fence rules apply with missing logs or a missing signed result?
   What outcome and lock state apply where those rules leave a gap?
   For example, the signed result reports success, then cleanup fails and
   the closed logs or the termination evidence never arrive.
   Pod absence alone cannot establish success (ADR 416 decision 3).
2. If the node disappears during cancel grace or the pod stays in
   `Terminating` after deletion, what deadline, outcome, lock state and
   condition for environment release apply to each operation?
3. [December 21, item 4](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7911121388)
   is a lead proposal only. Who can delete the pod by UID under ADR 136?
   How can the owner request fit the coordinator permissions and
   foreground Job deletion on claim loss?
   How do both launcher limits accommodate pool grace? Which grace
   applies if the pool changes while the pod runs? The conflict blocks
   implementation pending the owner decision and an RFC for any ADR change.
4. On node loss without cancellation or confirmed termination, what
   happens to the job token and step credentials during the wait and
   at the deadline?
   How does the server handle late results, logs and state writes during
   the wait, at an unconfirmed end and after force-unlock? Which authority
   and identity checks, responses and denial records apply at each point?
5. For [operation-job](../archive/2026-12-21-operation-job/proposal.md), "Not fixed by this
   change", who records the pod UID and where? How does the coordinator
   check a Job another principal created under the claim name, including
   ownership, `parallelism`, `completions` and `backoffLimit` (item 3)?
   What limits apply to helper read count and total bytes, refused
   connections and audit rates, and checkout volume size (7)? How does
   the server audit a refusal before the session opens or after it ends,
   including when the coordinator cannot release the claim (9)?
6. Which signal starts the node loss wait? Where does the server persist
   the start and deadline under the namespace fence across restart and takeover?
7. How does the server authenticate a result for the bound claim and pod
   UID? The spike did not authenticate the result. ADR 427 decision 1
   covers the socket peer for credential delivery. Which result protocol
   should the lead specify with `operation-job`?
8. How does recovery use the OpenTofu force-unlock with `unit:write-forced`
   (ADR 239)? Which action and permission release a Pulumi stack lock?
   For each tool, which audited event clears both banners after the check?
9. For a failed plan on a lost node, how does the server order token and
   credential revocation, state lock release and permission to run again
   while the old pod may still run?
10. Does the pool accept exactly 30 seconds and exactly 30 minutes?
