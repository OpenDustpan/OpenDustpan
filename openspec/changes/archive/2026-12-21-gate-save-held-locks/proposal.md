Issue: #2216 (gap 1). Gaps 2 and 3 are on main from the archived change claim-gate-read-error.

## Why

**Persona: namespace administrator.** A namespace administrator saves a gate at `state.write`, for example a freeze, while an OpenTofu client holds the lock of a workspace. The lock was taken under the old gates. The holder can still write state versions under that lock until it ends, so a long lock carries writes past the new gate. Nothing tells the administrator.

ADR 335 decides this (owner, 2026-11-07): a held lock is not changed by a new gate (decision 4), a save of a gate needs an explicit flag when locks are held, and without the flag the save answers 409 and lists each lock with its unit, its holder and its time (decision 5), and the docs make this very obvious (decision 6).

The user path this change must make work:

1. **CLI.** The OpenTofu CLI applies through the HTTP backend, and a client holds the lock of the workspace.
2. **API.** The administrator saves a gate at `state.write`: `PUT /api/dustpan/v1/namespaces/{namespace}/gates/{id}`. The answer is 409 with the code `gate.held-locks` and the field `heldLocks`, one item for each held lock.
3. **API.** The administrator repeats the save with `"acceptHeldLocks": true`. The gate is stored, and the audit entry of the save names each held lock.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Tools hold locks in the scope of a gate at `state.write` | 409 `gate.held-locks`: the count of the held locks, and that a held lock is not changed by the gate. `heldLocks` lists each lock. | Repeat the `PUT` with `"acceptHeldLocks": true` in the body. |
| The server cannot read the held locks | 503 `gate.unavailable`. The server stores nothing. | `curl "$SERVER/health/ready"`, then repeat the call. |

## What Changes

- The gate document gets the request field `acceptHeldLocks`.
- The save of a gate at `state.write` reads the tool locks that are held on the stacks and workspaces in its scope, from the inventory. Without `acceptHeldLocks`, a held lock answers 409 with the NEW code `gate.held-locks`, and the NEW field `heldLocks` of the error body lists each lock: `unitID`, `tool`, `namespace`, `name`, `holder`, `since`.
- With `acceptHeldLocks`, the save goes on. `gate.HeldLockChanges` (NEW) gives the changes that name the held locks, and `ConfigService.PutGate` puts them in the audit entry of the save. `PutGate` refuses any other change of the caller, and a held lock line that is empty, longer than 512 bytes or holds a control character.
- A read of the locks that fails refuses the save with 503: fail closed.
- `docs/reference/gate-config-api.md` gets the section "Held locks", the field and the 409 row. `docs/guides/state-write-gates.md` explains the rule where it explains the lock.

Out of scope: the console shows the held locks before a person saves a gate (ADR 335 decision 6). The console is in its own repository.

## What main already does

- `pkg/gate/statewrite.go`, `docs/guides/state-write-gates.md`: a state version under a lock that passed `state.write` does not meet the gates again.
- `internal/api/server/gate_objects.go` (`writeGate`): the save of a gate reads no lock.
- `pkg/inventory`: `Entry.Lock` holds the tool lock of a unit with its holder and its time.

## ADR check

**ADR 335: Gate decisions: deny gates, held locks, unlocked declares and the engine port** (owner-tagged, all decisions).

- Decisions that apply: 4, 5 and 6. Current rule: ADR 335, with ADR 377 and ADR 395, which change decisions 7 and 1 only.
- Quote, decision 4: "A lock that is held when a gate is saved is not changed by that gate. A new gate applies at the next lock."
- Quote, decision 5: "Without the flag, the save answers 409 and changes nothing. The answer lists the held locks: for each lock, the unit, the holder and the time. With the flag, the save goes on. The audit entry names the held locks."
- Effect: this change does what decisions 4 and 5 say, and the docs part of decision 6.
- Conflict: none.

ADR 335 leaves two points open: whether the flag covers a gate at another decision point, and which kinds of lock the answer lists. The code settles both:

- Only a gate at `state.write` meets a held lock. The exemption of a held lock exists only at `state.write`: the other decision points run at the steps of a job, not under a tool lock. So the save of a gate at another decision point reads no lock.
- Only a tool lock passed `state.write`: the lock of the TFE-compatible API and of the HTTP backend meets the gates, and a manual lock never does (`internal/api/stategate`, `CheckedPaths`). So the answer lists the tool locks of the inventory, of both tools, and no manual lock.

**ADR 230: gate configuration actions, routes, errors and audit.** ADR 335 extends decision 4 with the 409. Effect: the error table of the reference names `gate.held-locks`. Conflict: none.

## Open questions

none

Questions that were considered:

- Does a gate in `evaluate` mode need the flag? Yes. ADR 335 decision 5 says "a save of the gate", with no exception, and a held lock skips the decision records of the new gate too.
- Does a blueprint or a profile scope read locks? No. Such a scope takes no write of a gate, and the chain of a unit at `state.write` holds no blueprint and no profile.
- Is the check a security guard with one layer for each step? No. The caller can always send the flag: the check makes the effect of a save visible, it does not refuse an attacker. The service still refuses a held lock line that is not valid, so the entry cannot hold a forged change.
