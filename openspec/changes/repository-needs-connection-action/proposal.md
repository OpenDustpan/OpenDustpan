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
| 403 | The code `access.denied`, the missing action, the kind of the object, and the action that a person needs to grant it | An administrator grants `namespace:use-git-host-connection` on the namespace |

## What Changes

- A write of the settings that sets another repository needs `namespace:use-git-host-connection` on the namespace. It does not matter whether the settings name a connection or whether the namespace has a default one.
- A write that clears the connection of the settings needs the action in each case, also when the server finds no default connection.
- A write with an `Idempotency-Key` needs the action when its body sets a repository.

Out of scope:

- The start of a job. A person who only starts plans needs no action on the connection of the settings. The person who chose the repository had it.
- Settings that exist. They stay as they are.
- A change of only the branch or the directory of the same repository. In this change it needs no action on the connection. Question 2 asks the owner about the branch.
- A job start whose location names a repository. It needs `unit:define-steps`, and #1305 covers one that names a connection.

## What main already does

- A write that names another connection, or that changes the effective connection, needs the action (`NeedsOf` in `internal/unitsettingssvc/unitsettingssvc.go`).
- The route records the denial and tells the caller nothing about the connection (`authorizeExtra` in `internal/api/settings/serve.go`).

## Usability

- A `maintainer` of the namespace holds the action, so nothing changes for that person. A `maintainer` of only one workspace needs a second grant to change the repository.
- A write that keeps the repository needs no action on the connection, for example a change of the runner pool. With an `Idempotency-Key`, the server cannot compare the body with the first record, so the body of such a write must hold no repository, or the caller needs the action.

## ADR check

- **ADR 271, decision 6**: "The action `namespace:use-git-host-connection` on the object `namespace:<ns>/git-host-connection:<id>` is necessary, in addition to the action on the unit, when a code location or a Catalog request home names a connection." This change extends the decision to a location that names no connection and uses the default one. The owner decides it. Current rule: ADR 271, with ADR 286, 299, 300, 303, 336 and 374.

## Open questions

1. **The owner decides**: when does a change of the repository need the action, if the settings name no connection? Both options check the save only.

   | Option | Rule | What it costs or leaves open |
   | --- | --- | --- |
   | A, the wide rule. This change builds it and recommends it | Each change of the repository needs the action | In a namespace with no connection, a maintainer of one workspace cannot set its repository alone |
   | B, the narrow rule | A change of the repository needs the action only when the namespace has a default connection | A person can set a repository before the first connection exists. That connection becomes the default one, and the jobs of the workspace can then read a repository that nobody approved for it. The server must also refuse the save when it cannot read the default connection |
2. **The owner decides**: does a change of only the branch need the action too? Today the location selects only what a job reads. With the write-back, it also selects where the server writes: the branch that a direct push changes, or that a review request targets. A person with `unit:manage` and `unit:write-back` can then select another branch of the same repository. The delivery is a review request by default, and the server writes only the files that the settings list for the write-back.

   | Option | Rule | What it costs or leaves open |
   | --- | --- | --- |
   | A. This change recommends it | A change of the branch needs the action, as a change of the repository does | A maintainer of one workspace cannot change its branch alone |
   | B. This change builds it | A change of the branch needs no action on the connection. `unit:write-back` and the rules of the Git host for the branch are the protection | A person with both unit actions can send an edit to each branch that the Git host does not protect |
