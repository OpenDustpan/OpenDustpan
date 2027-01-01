Issue: #2324 (the second and the third of the three writes: the Pulumi stack import and the Pulumi restore). The change `unlocked-write-state-facts` did the first.

## Why

**Persona: namespace administrator.** A namespace administrator saves a gate at `state.write` that stops the removal of a database: `context.state.available && context.state.removed.contains("<URN>")`. A person runs `pulumi state delete <URN>`, which sends a stack import. The state facts of that write are empty, so the gate never matches, and nothing shows that.

ADR 342 decides this (owner, 2026-11-07).

The user path this change must make work:

1. **API.** The administrator saves the gate: `PUT /api/dustpan/v1/namespaces/{namespace}/gates/{id}`.
2. **CLI.** `pulumi stack import` of a state without the resource. The server answers 403 with the message of the gate.
3. **CLI.** The same import of a state that keeps the resource goes on.
4. **API.** A restore of a version without the resource answers 403, and a restore of a version with it goes on.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The state is over the bound of depth or resources | 403 with the code `gate.limit`. | `GET /api/dustpan/v1/settings` shows the bounds `gates.stateFacts.*`. |
| The server cannot count the resources of a state | 403 with the code `gate.unavailable`. | The text names the state and the reason. For the new state: correct the file, then import again. For the content of the current state that is lost: try again, and if the error stays, an operator copies the one stored file back from a backup. For a current state over a bound, a `pulumi up` whose result is under the bound replaces it. |
| The body does not arrive in 30 seconds | 408 with the code `state.read-timeout`. | `pulumi stack import` |
| Another update saved a state after the gates read it | 409: the state of the stack changed, run the command again. | `pulumi stack import` |

## What Changes

- With the gates on, an import and a restore of a Pulumi stack give the gates `state.available`, `state.resources` and `state.removed`. With the gates off, the server reads no state for them.
- The server reads the body of an import within bounds of size, depth, resources and time. It reads the stored states within the memory limit of the bodies in flight.
- A read that fails refuses the write, with the reason and a denied audit entry. No gate sees an empty fact.
- The store saves the new state only over the state that the gates read. It checks this in the transaction of the write.
- `gates.stateFacts.maxCheckpointBytes` (NEW, read-only) shows the size bound of a Pulumi state. The other settings of `gates.stateFacts` hold for both tools.
- `docs/guides/state-write-gates.md` and `docs/reference/settings-api.md` say this.

Out of scope: options B, C and D of RFC 119.

## Usability

- `pulumi state delete`, `unprotect`, `move` and `rename` are imports, so one gate covers them all.
- The 409 says the next step, and the step is the same command that the person already ran.

## What main already does

- `internal/api/tofuhttp/state_write.go`: the unlocked write of the OpenTofu HTTP backend fills the facts, with the same rules.
- `internal/api/pulumi/updates.go`: an import and a restore meet the gates with no state change, so `state.available` is false.
- `internal/api/stategate` (`precheck`): a write whose state the adapter could not read is refused with `gate.limit` or `gate.unavailable`.

## ADR check

- **[ADR 342](../../../../docs/adr/0342-gates-read-state-facts-for-three-more-writes.md) decisions 1 to 4 (owner-tagged).** "the Pulumi stack import (operation kind `state-import`), the Pulumi restore of a stack version (operation kind `rollback`)". This change does the two writes. The ADR does not decide the values of the limits. The values here are a choice of this change: the bound of one checkpoint (32 MiB by default), a depth of 100, 100000 resources and 30 seconds. They are the bounds that the OpenTofu write already has. No conflict.
- **ADR 365 (changes decision 3 of ADR 342).** A client-encrypted OpenTofu state is not a read failure. The Pulumi CLI has no such state: it encrypts single values and never the list of resources. No conflict.
- **ADR 250 (owner-tagged).** The adapter, the admission and the store each stop a write whose state was not read or has changed. No conflict.
- **ADR 12 and ADR 13.** The count of Pulumi resources is in a package of the Pulumi adapter. The gate package gets only the tool-neutral change. No conflict.

## Open questions

none

Questions that were considered:

- Does a resource that waits for its delete count as removed? Yes, when the current state holds it as a live resource. A gate that protects the resource must see that the state gives it up.
- Does a restore with the gates off read the state? No. It works as before.
