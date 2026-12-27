---
version: 1
---

Issue: none. The lead asked for this change on 2026-12-22, for ADR 440.

## Why

**Persona: pool administrator.** A pool administrator lets a runner with the isolation `process` join. By ADR 440, a step on this runner uses the network of the machine: it can reach localhost, the local network and the metadata service of a cloud machine. The operator of the machine sees a warning in the log of the runner. The pool administrator sees nothing. They want to see in the server which runners give a step the network of their host.

Evidence (origin/main at the time of this change):

- `runnerJSON` in internal/api/runnerpools/admin.go has `isolation` and no field for the network.
- docs/reference/runner-api.md lists the fields of a runner entry, and none names the network.
- `runner.Pool` in pkg/runner/runner.go has no egress setting. `ProxySettings` holds the ranges that the job proxy may open. They are not a limit on the network of a step.

## What Changes

- An entry of the runner list has the new field `network`. It is `host` for the isolation `process`, and `separate` for `kubernetes`, `gvisor` and `firecracker`.
- The value comes from the isolation that the server stored at the join. The runner does not send it. An isolation that the server does not know gives `host`, so that a reader never sees a limit that nobody checked.
- The guide of the runner pools says what a step on `process` can reach.

## Not in this change

ADR 440 also says that the server refuses a pool with an egress limit that lists `process`, and gives no job of such a pool to a `process` runner. The server has no egress limit of a pool today, so there is nothing to check. ADR 440 binds the change that adds the limit to both rules: one at the save, and one at the claim for a row that a restore or another version wrote.

## Usability

- The value is a word, not a flag, so a later value, for example for a network in user space, does not break a reader.
- The guide names the effect: a step on this runner can reach each service of the machine.

## ADR check

**ADR 440: The sandbox `process` uses the network of the host, and the operator names it.** "The API names the network of each runner". This change does that. No conflict.

**ADR 137: The machine coordinator.** Decision 6 gives the other isolations of the machine coordinator their own network. The value `separate` says this. No conflict.

**ADR 430: Proxy rules.** A claim with proxy rules never runs on `process`. This change does not touch the claim. No conflict.

## Open questions

Open questions: none. The project owner decided on the network on 2026-12-22 (ADR 440). The lead asked for the field on 2026-12-22.
