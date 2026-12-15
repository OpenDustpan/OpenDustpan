# Reconcile completion and cancellation

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

Omar is an on-call operator. After a node loss he must tell a completed apply
from a lost connection, and he must never repeat a change by accident.

1. **API.** `GET /api/dustpan/v1/namespaces/acme/jobs/{job_id}` shows the
   outcome and its evidence: the result, the log closure and the termination
   of each container. An uncertain end shows "The termination of the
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

## Impact

Test operation-job and both adapters together with real cancellation and
coordinator restart. Show the outcome and reason in the API and console. Link
the decision record for a refusal. Keep secret values out of the result.

## ADR check

- ADR 416 decision 3 (owner): "The server requires the recorded result, closed logs and consistent termination evidence. A helper exit of zero alone cannot prove success." and "Never replay a changing command after a recorded start." Changed by: none. Current rule: this ADR.
- ADR 136 decision 1 (owner): "One Job for each claim". Changed by: ADR 139, ADR 305, ADR 416 changes decisions 2 and 5. Current rule: this ADR, with ADR 139, 305, 416.
- ADR 100 decision 9 (untagged): "A takeover never repeats a change". Changed by: no item of the list names decision 9 (`awk '/^Changed by:/,/^## /' docs/adr/0100-*.md | grep "decision 9"` gives no output); ADR 125, 130, 145, 286 and 314 change ADR 100 with no decision number, and none of them is about a takeover. Current rule: this ADR, with ADR 110, 125, 128, 130, 135, 139, 144, 145, 148, 190, 213, 258, 263, 286, 299, 304, 314, 353, 386. It stays in force under ADR 416.

## Open questions

1. The grace bounds and the evidence required after node loss. Decides: the
   owner, after the lead proposes them.
2. The authentication of a result message from the workload. The spike did
   not authenticate the result. This depends on the protocol of
   operation-job open question 1. Decides: the owner, after the lead
   proposes it.
3. The adversarial second pass by a model of another provider
   (`openspec/project.md`, proposal rule 6) has not run. Decides: the lead
   runs it and records each answer here.
