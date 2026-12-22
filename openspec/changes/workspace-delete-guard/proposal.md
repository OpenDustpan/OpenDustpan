---
version: 1
---

Issue: #925 (part 2 of 2: the OpenTofu path).

## Why

**Persona: namespace administrator.** A Namespace administrator wants a workspace that still manages resources never to leave the server by mistake. Main has this guard for a stack. `tofu workspace delete` still deletes a workspace with live resources for each caller with `unit:manage`, and no message warns the person.

The user path:

1. **CLI.** A maintainer runs `tofu workspace delete prod` for a workspace with resources. OpenTofu prints "workspace cannot be safely deleted because it is still managing resources". The workspace stays.
2. **CLI.** The maintainer adds `-force`. The server answers 403, and the message names `unit:delete-forced`. The workspace stays.
3. **API.** The audit log of the namespace holds a denied entry with the action `unit:delete-forced`.
4. **CLI.** An admin runs the command with `-force`. The workspace is deleted, and its audit entry has the action `unit:delete-forced`.
5. **Docs page.** "Delete a workspace that still has resources" in `docs/guides/deleted-units.md`.

Errors that a person can meet, and the one command that helps:

| Error | What the person sees | The command that helps |
| --- | --- | --- |
| Delete with no `-force`, with resources or an encrypted state | The fixed text of go-tfe above. The detail in the answer of the server says which of the two it is. | `tofu destroy` |
| Delete with `-force`, without the action | `403`: "the workspace still manages resources. A forced delete needs the action unit:delete-forced. Run tofu destroy first, or ask an administrator for the action." | `tofu destroy` |
| The state changed during the delete | `409`: "the state changed during the delete. Run the command again." | The same command |

## What Changes

Three parts, in this order:

1. **The check on `DELETE`.** `DELETE` of a workspace with resources needs `unit:delete-forced`, next to `unit:manage`. A refusal writes a denied entry. The workspace service refuses alone too.
2. **The refusal of a safe delete.** The workspace service gets `SafeDelete`. It refuses a workspace with resources, and a workspace whose state the server cannot read.
3. **`can-force-delete`.** Each workspace document has this permission, for each caller. Its value is true when the caller has `unit:manage`.

**Part 3 lands in the same pull request as the two safe-delete routes, or after them, never before.** OpenTofu tests only that `can-force-delete` is present, and then calls safe-delete. With the permission and without the routes, each `tofu workspace delete` fails with 404.

Shared with another change: task 2.3.2 of `write-state-version-unit-state-follows-trigger-start` (#1211) adds the two safe-delete routes and their refusal for followers. This change does not add the routes. It adds the service method that the routes call. The contract is in `design.md`.

Out of scope:

- The two safe-delete routes and the refusal for followers (#1211, task 2.3.2).
- The capability flag for the button "create destroy change order" of the console. It stays on #925.
- A stored count of the resources of a workspace. The delete reads the current state one time.

## Usability

- A maintainer who deleted a workspace with resources before now gets a refusal. The release notes say it.
- The fixed text of go-tfe is also the text for an encrypted state. The guide says so, because the server cannot change the text (ADR 153 decision 10).

## What main already does

Read on main at 59ab2ca:

- `internal/api/tfe/workspaces.go` `deleteWorkspace` checks `unit:manage` and calls `workspace.Service.Delete`. It does not look at the state.
- `workspacePermissions` in the same file has no `can-force-delete`. Proof: `rg -n 'can-force-delete|actions/safe' internal/api/tfe` prints nothing.
- `DeleteWorkspace` of the store refuses a locked workspace and one with a pending state version, in its transaction. It does not compare the current state version, so a run that ends between a count and the delete is not seen.
- `workspace.IsClientEncrypted` finds a state that OpenTofu encrypted on the client.
- `identity.ActionUnitDeleteForced` exists, and no built-in role below `admin` holds it. `internal/api/pulumi/pulumi.go` `forceDelete` is the same check for a stack.
- `docs/guides/deleted-units.md` says that the delete of a workspace does not check `unit:delete-forced` in this version.

## ADR check

- **ADR 309 decision 3 (owner-tagged).** Quote: "by default, a delete of a unit that still has resources is blocked", and "An explicit override needs a separate permission". Effect: parts 1 and 2 do this for a workspace. Conflict: none.
- **ADR 153 decision 10 (not owner-tagged), changed by ADR 309.** Quote: "The workspace resource always has the permission `can-force-delete`, for every caller. Its value is true when the caller has `unit:manage`, else false." Quote: "Safe-delete of a workspace whose current state version is opaque answers 409 as if the state held resources, unless the workspace has no state version." Quote: "The detail never names a unit". Effect: parts 2 and 3 follow the text. Conflict: none.
- **ADR 153 decision 18 (not owner-tagged).** Quote: "A forced delete needs `unit:manage`, as a delete does, and has no separate action now." ADR 309 decision 3 is later and owner-tagged, and asks for the separate permission. Main already follows ADR 309 for a stack. Conflict: none, the later decision applies.
- **ADR 25 decision 5 (not owner-tagged), extended by ADR 153.** The TFE-compatible API keeps its wire shape. The change adds one member that go-tfe knows. Conflict: none.
- **ADR 250 (owner-tagged).** The handler, the service and the store each refuse alone, and each guard has a removal test. Conflict: none.

## Open questions

none

Considered and answered:

- Does an encrypted state need the override on `DELETE`? Yes. The server cannot show that it holds no resources, and main counts a stack that it cannot read as one with resources.
- Is `can-force-delete` false for a caller without `unit:delete-forced`? No. ADR 153 decision 10 ties the value to `unit:manage`, and OpenTofu does not read the value.
- Which action has the audit entry of a delete with no resources? `unit:manage`, as for a stack.
- Do data sources count? No. A data source is read, not managed. Only entries of `resources` with the mode `managed` and at least one instance count.
