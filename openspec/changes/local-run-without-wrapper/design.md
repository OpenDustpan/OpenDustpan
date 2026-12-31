## Context

The target is docs/roadmap.md M8 item 6 and #4120. See proposal.md for the baseline and ADR check.

## ADR check

See [the proposal](proposal.md#adr-check) for the decisions and amendments. Keep the existing state lock (26), fencing and forced permission (44, 239), whole-unit exclusion (302, 368) and actor identity (369). The initial lock route adds no job transition. The queue acts before a runner requests a claim. A refusal remains final under ADR 302 decision 2.

## Agent decisions and tradeoffs

- Follow the [TFE lock action](https://developer.hashicorp.com/terraform/cloud-docs/api-docs/workspaces#lock-a-workspace). The TFE lock body supplies optional text. It cannot prove the identity of a program or confer a claim. At the stored access-token boundary use local-without-wrapper instead of caller text. This includes scripts with the same credential. Keep session, job and HTTP backend behavior separate. Use the existing subject and token binding. Never authorize, select a queue or infer claim ownership from the reason.
- Keep the 409 words that go-tfe parses for client retry. Add errors[0].meta.lockID for a visible token-bound local holder with a server-shaped ID. Prefer the snapshot that refused the write. A subsequent read can race unlock or reacquisition. The ID is diagnostic only. A shared credential cannot distinguish two laptops on a later TFE unlock or declare. Follow [OpenTofu state locking guidance](https://opentofu.org/docs/language/state/locking/) and use distinct credentials. Avoid force-unlock while work can still write.
- Keep membership, state gates, service checks and compare-and-swap on acquisition and retry. A repeated lock on a held workspace writes no new decision (internal/api/tfe/repeat_test.go). Preserve manual lock errors and job caller redaction. GET /api/v2/workspaces/{id} requires unit:read. POST /api/v2/workspaces/{id}/state-versions requires unit:write. Keep the existing override rules.

## Remaining design and dependencies

### Wait before dispatch

Check manual, scheduled, background and retry paths before runner allocation. Under the workspace fence, check the current lock, active claims and earlier waits. Identify a plain acquisition by its server-recorded origin and binding. A session can copy the reason string. Never use that string as proof.

Join the [shared FIFO](../strict-case-takes-turns/design.md#automatic-continuation) under workspace serialization in both stores. Use its sequence and scoped predecessor key. Bind this position to the namespace, workspace, job, actor and lock acquisition IDs. A waiting job has no runner, token or apply claim. Persist the holder, interval, reason, end cause and wait evidence with the transition. Check job and workspace visibility before showing holder details.

A committed release, fenced expiry or force-unlock wakes the queue. Reconcile missed events after restart or failover. A notification alone proves no release. Define a lease and renewal policy with fencing before enabling expiry.

At the head, recheck actor identity, permissions, gates, ownership, namespace fence, lock, claims, source, plan, approval and current state version. Reject stale plans and their approvals. Defer on read failure. Check versions again at dispatch for reads outside the transaction. Serialize admission with authorized cancellation. A committed cancellation retires the position and prevents dispatch even on replay. Admit the same eligible job once and preserve order across competing workers.

### Acquisition race

A local acquisition can still win after dispatch. Bind the refusal to the exact job attempt and lock snapshot under the fence. Record the refusal and reconcile an interrupted block before the attempt can proceed. Store no claim. Return 422 `claim-locked`. The job stays `blocked` across release and restart. Show the new-job request and only authorized holder details. Create no wait or successor for this refusal. The automatic successor in strict-case-takes-turns applies only to strict claim conflicts.
