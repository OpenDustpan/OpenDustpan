---
version: 4
---

## Why

**Persona: namespace administrator.** An administrator gives a developer the right to manage one workspace. The administrator does not give the right to use the Git host connections of the namespace. Today the developer can still choose any repository that the default connection reads. The settings then name no connection, so the save asks for no action on it.

The user path:

1. **API.** The developer sends `PUT .../units/{unit_id}/settings` with another `repository`.
2. **Errors.** The server answers 403.
3. **Docs page.** The reference "Unit settings API" names the action that is missing.

| Error | What the answer says | What helps |
| --- | --- | --- |
| 403 | The code `access.denied` | An administrator grants `namespace:use-git-host-connection` on the namespace |

## What Changes

- A write of the settings that sets another repository needs `namespace:use-git-host-connection` when a connection applies to it. The default connection counts too.
- A write with an `Idempotency-Key` needs the action when its body sets a repository and a connection applies.

Out of scope:

- The start of a job. A person who only starts plans needs no action on the connection of the settings. The person who chose the repository had it.
- Settings that exist. They stay as they are.

## What main already does

- A write that names another connection, or that changes the effective connection, needs the action (`NeedsOf` in `internal/unitsettingssvc/unitsettingssvc.go`).
- The route records the denial and tells the caller nothing about the connection (`authorizeExtra` in `internal/api/settings/serve.go`).

## Usability

- A `maintainer` of the namespace holds the action, so nothing changes for that person. A `maintainer` of only one workspace needs a second grant to change the repository.
- A write that keeps the repository needs no action on the connection, for example a change of the runner pool. With an `Idempotency-Key`, the server cannot compare the body with the first record, so the body of such a write must hold no repository, or the caller needs the action.

## ADR check

- **ADR 271, decision 6**: "The action `namespace:use-git-host-connection` on the object `namespace:<ns>/git-host-connection:<id>` is necessary, in addition to the action on the unit, when a code location or a Catalog request home names a connection." This change extends the decision to a location that names no connection and uses the default one. The owner decides it. Current rule: ADR 271, with ADR 286, 299, 300, 303, 336 and 374.

## Open questions

1. **The owner decides**: does a change of the repository need the action when the default connection applies? The recommendation is yes, at the save only.
