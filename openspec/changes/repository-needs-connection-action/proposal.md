---
version: 4
---

## Why

**Persona: namespace administrator.** An administrator gives a developer the right to manage one workspace. The administrator does not give the right to use the Git host connections of the namespace. Today the developer can still choose any repository that the default connection reads. The settings then name no connection, so the save asks for no action on it.

The user path:

1. **API.** The developer sends `PUT .../units/{unit_id}/settings` with another `repository`.
2. **Errors.** The server answers 403.
3. **Docs page.** The guide "Connect GitHub" has this case and the two ways to solve it. The reference "Unit settings API" names the action.

| Error | What the answer says | What helps |
| --- | --- | --- |
| 403 | The code `access.denied`, the missing action, the field that triggered it, the kind of the object, and the action that a person needs to grant it | An administrator grants `namespace:use-git-host-connection` on the namespace |

## What Changes

The owner approved both options A on 31 December 2026.

- A write of the settings that changes `codeLocation.repository`, `codeLocation.connection` or `codeLocation.ref` needs `namespace:use-git-host-connection` on the namespace. A change includes a set, a change and a clear. It does not matter whether the settings name a connection or whether the namespace has a default one.
- A write that only changes `codeLocation.directory` or the runner pool needs no new action.
- A `DELETE` of the settings needs the action when the record names a connection, a repository or a branch, because it clears those fields. A record that names none of them needs no such action for the removal.
- A write with an `Idempotency-Key` needs the action when its body names a connection, a repository or a branch.
- The 403 answer names the missing action, the field that triggered the refusal and the action that a person needs to grant it. It does not name a connection from the request.

Out of scope:

- The start of a job. A person who only starts plans needs no action on the connection of the settings. The person who chose the repository had it.
- Settings that exist. They stay as they are.
- A change of only `codeLocation.directory` of the same repository. It needs no action on the connection.
- A job start whose location names a repository. It needs `unit:define-steps`, and #1305 covers one that names a connection.

## What main already does

- A write that names another connection, or that changes the effective connection, needs the action (`NeedsOf` in `internal/unitsettingssvc/unitsettingssvc.go`).
- The route records the denial and tells the caller nothing about the connection (`authorizeExtra` in `internal/api/settings/serve.go`).

## Usability

- A `maintainer` of the namespace holds the action, so nothing changes for that person. A `maintainer` of only one workspace needs a second grant to change the repository, the connection or the branch.
- A write that keeps the connection, the repository and the branch needs no action on the connection, for example a change of the runner pool or the directory. With an `Idempotency-Key`, the server cannot compare the body with the first record, so the body of such a write must hold no connection, repository or branch, or the caller needs the action.

## ADR check

- **ADR 271, decision 6**: "The action `namespace:use-git-host-connection` on the object `namespace:<ns>/git-host-connection:<id>` is necessary, in addition to the action on the unit, when a code location or a Catalog request home names a connection." The owner approved the extension to a code location that names no connection and uses the default one, and to the branch, on 31 December 2026. There is no conflict. Current rule: ADR 271, with ADR 286, 299, 300, 303, 336 and 374.
- **ADR 472, decision 1**: "Three rules, in this order. The first rule that answers gives the result `verified`." This change adds no rule for the verification of a write-back and keeps the separate checks of ADR 472. There is no conflict.

## Open questions

Open questions: none

Questions considered and answered:

- When does a change of the repository need the action, if the settings name no connection? The owner answered A on 31 December 2026: each change of the repository needs the action, also when the settings name no connection and when the namespace has no default connection. A default connection can come later and then read a repository that nobody approved for the unit.
- Does a change of only the branch need the action too? The owner answered A on 31 December 2026: yes. The branch is one of the three code location fields that need the action, as a change of the repository or the connection does.
