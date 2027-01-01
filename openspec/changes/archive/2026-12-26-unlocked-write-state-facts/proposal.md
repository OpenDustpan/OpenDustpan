Issue: #2324 (the first of the three writes: the unlocked write of the OpenTofu HTTP backend). The Pulumi stack import and the Pulumi restore are later changes of the same issue.

## Why

**Persona: namespace administrator.** A namespace administrator saves a gate at `state.write` that stops the removal of a resource: `context.state.available && context.state.removed.contains("aws_s3_bucket.data")`. An OpenTofu client pushes a state with no lock through the HTTP backend (`tofu state push -lock=false`, under the unlocked-write switches). The state facts of that write are empty, so the gate never matches, and nothing shows that.

ADR 342 decides this (owner, 2026-11-07): the unlocked write of the HTTP backend fills `state.available`, `state.resources` and `state.removed` (decision 1); the server reads the body with a size, a depth and a time limit, the limits are settings, and the API shows their effective values (decision 2); a read that fails refuses the write, and a client-encrypted state is not a failure (decision 3, changed by ADR 365); the counts follow the rule of the restore (decision 4).

The user path this change must make work:

1. **API.** The administrator saves the gate: `PUT /api/dustpan/v1/namespaces/{namespace}/gates/{id}`.
2. **CLI.** `tofu state push -lock=false` of a state that removes the resource. The server answers 403 with the message of the gate and the text that resources may exist that no stored state records.
3. **CLI.** The same push of a state that keeps the resource goes on.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The state is over a bound of the read | 403 with the code `gate.limit`. | `GET /api/dustpan/v1/settings` shows the bounds `gates.stateFacts.*`. |
| The server cannot read the state | 403 with the code `gate.unavailable`. | `tofu state pull`, check the state, then push again. |
| Another version became current after the gates read the state | 409: the state conflicts with the current state. | `tofu state pull`, then push again. |

## What Changes

- `gate.StateChange` is valid for the operation `unlocked-write` too. An unlocked write can be the first state of its unit, so its change can name no current version.
- `workspace.Service.ReadWriteChange` (NEW) reads the change of a write of a plain state: the count of resource instances of the state, and the addresses that the current state holds and the state does not hold. It bounds the size (the bound of one state version), the depth (100) and the count of instances (100000), and fails closed as the read of the restore does.
- `workspace.StreamInput.ExpectCurrent` (NEW): the store finalizes the write only if the current version is still the one that the gates read (`FinalizeStateVersionExpecting`, in the finalize transaction), and refuses it with `ErrConcurrentModification` otherwise. The write then leaves no blob and no pending version.
- The HTTP backend reads the body of a write with no lock for at most 30 seconds and the bound of one state version, gives the gates the change, and writes the body that it read, with the expected current version. A write under the lock of the caller streams as before. With the gates off, the write streams as before and the server reads no state.
- The settings `gates.stateFacts.maxBytes`, `gates.stateFacts.maxDepth`, `gates.stateFacts.maxInstances` and `gates.stateFacts.readTimeout` (NEW, read-only) show the bounds.
- `docs/guides/state-write-gates.md` (the matrix and the rule) and `docs/reference/settings-api.md` (the bounds).
- The e2e step `denyUnlockedRemoval` of the HTTP backend gate run drives the user path with the real OpenTofu CLI.

## What main already does

- `internal/api/tfe/states.go` (`rollbackState`) and `pkg/workspace/rollback_change.go` (`ReadRollbackChange`): the restore of the TFE-compatible API fills the facts, with the same counts and the same fail-closed rules.
- `internal/api/tofuhttp/state_write.go` (`postState`): a write with no lock meets the gates with no state change, so `state.available` is false.
- `internal/api/stategate` (`precheck`): a write whose state the adapter could not read is refused with `gate.limit` or `gate.unavailable`.

## ADR check

**ADR 342: Gates read state facts for three more writes** (owner, all decisions). Current rule: ADR 342, with ADR 365.

- Quote, decision 1: "For these writes, the server sets `state.available` to `true` and fills `state.resources` and `state.removed`: the unlocked write on the OpenTofu HTTP backend (operation kind `unlocked-write`), ..."
- Quote, decision 2: "The read has a size limit, a depth limit and a time limit. The limits are settings. The API shows their effective values."
- Effect: this change does decisions 1 to 4 for the first write. The limits are read-only settings that show the code bounds, as the bounds of the PostgreSQL store are. ADR 342 does not decide the values; this change uses the bounds that the server already has for one state version (`--max-state-bytes`), for the depth of a state (`MaxStateDepth`) and for the instances of the restore (`MaxRollbackInstances`), and 30 seconds for the time.
- Conflict: none.

**ADR 365** changes decision 3 of ADR 342: a client-encrypted state is not a read failure. Effect: such a write goes on with `state.available` false and the warning of the restore. Conflict: none.

## Open questions

none

Questions that were considered:

- Does the first state of a workspace fill the facts? Yes: the current state is empty, so `state.removed` is empty and the write expects no current version.
- Does the TFE-compatible unlocked write fill the facts? No. ADR 342 names the HTTP backend only. The guide says so.
- With the gates off, does the server read the state? No. No gate reads a fact, so the write streams as before, and a state that the read would refuse still reaches the store and its own checks.
