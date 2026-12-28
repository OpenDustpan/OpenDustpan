## Context

The target is docs/roadmap.md M8 item 6 and #4120. See proposal.md for the baseline and ADR check.

## ADR check

See [the proposal](proposal.md#adr-check) for the decisions and amendments. Keep the existing state lock (26), fencing and forced permission (44, 239), whole-unit exclusion (302, 368) and actor identity (369). This slice adds no claim authority or job transition.

## Agent decisions and tradeoffs

- Follow the [TFE lock action](https://developer.hashicorp.com/terraform/cloud-docs/api-docs/workspaces#lock-a-workspace). The TFE lock body supplies optional text. It cannot prove the identity of a program or confer a claim. At the stored access-token boundary use local-without-wrapper instead of caller text. This includes scripts with the same credential. Keep session, job and HTTP backend behavior separate. Use the existing subject and token binding. Never authorize, select a queue or infer claim ownership from the reason.
- Keep the 409 words that go-tfe parses for client retry. Add errors[0].meta.lockID for a visible token-bound local holder with a server-shaped ID. Prefer the snapshot that refused the write. A subsequent read can race unlock or reacquisition. The ID is diagnostic only. A shared credential cannot distinguish two laptops on a later TFE unlock or declare. Follow [OpenTofu state locking guidance](https://opentofu.org/docs/language/state/locking/) and use distinct credentials. Avoid force-unlock while work can still write.
- Keep membership, state gates, service checks and compare-and-swap on acquisition and retry. A repeated lock on a held workspace writes no new decision (internal/api/tfe/repeat_test.go). Preserve manual lock errors and job caller redaction. GET /api/v2/workspaces/{id} requires unit:read. POST /api/v2/workspaces/{id}/state-versions requires unit:write. Keep the existing override rules.

## Remaining design and dependencies

Own the live runner wait before claim acquisition. Persist position by namespace and unit with a stable tie break. Serialize enqueue, holder changes and admission against active claims in both stores. Reconcile missed wakeups after restart. On release, expiry and force-unlock automatically reconsider the head. Before continuation check current actor, authority, namespace, owner, claim and fence in the same admission boundary. Fail closed on read errors. Cover manual, scheduled, background and retry entry points. Never restart a terminal job. The separate strict-case-takes-turns change owns an automatic successor after a blocked claim.

Do not infer expiry from a notification. Define a lease and renewal policy with fencing before enabling it. Persist holder interval, reason, end cause and wait evidence with the transition. None of these future transitions are enabled by the route slice.
