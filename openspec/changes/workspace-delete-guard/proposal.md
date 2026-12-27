---
version: 1
---

Issue: #925 (part 2 of 2: the OpenTofu path).

## Why

**Persona: namespace administrator.** A Namespace administrator wants a workspace that still manages resources never to leave the server by mistake. Main has this guard for a stack. For a workspace, each caller with `unit:manage` can delete the record of live resources with `-force` or with one API call.

OpenTofu has a guard of its own: with no `-force`, it reads the state and stops with "Workspace is not empty". That guard is on the client. It does not cover `-force`, a direct call, or the rule that only an admin decides about the override.

The user path:

1. **CLI.** A maintainer runs `tofu workspace delete -force prod` for a workspace with resources. The server answers 403, and the message names `unit:delete-forced`. The workspace stays.
2. **API.** The audit log of the namespace holds a denied entry with the action `unit:delete-forced`.
3. **CLI.** An admin runs the same command. The workspace is deleted, and its audit entry has the action `unit:delete-forced`.
4. **API.** A script calls the safe-delete route for a workspace with resources. The server answers 409, also for an admin.
5. **Docs page.** "Delete a workspace that still has resources" in `docs/guides/deleted-units.md`.

Errors that a person can meet, and the one command that helps:

| Error | What the person sees | The command that helps |
| --- | --- | --- |
| Delete without the action, with resources or a state that the server cannot read | `403`: "The workspace was not deleted. Its state still lists resources, or the server cannot read the state. If the state lists resources, run tofu destroy first. If not, ask an administrator with the action unit:delete-forced to delete the workspace." | `tofu destroy` |
| Safe delete, with resources or a state that the server cannot read | `409`. OpenTofu prints the fixed text of go-tfe, "still managing resources". | `tofu destroy` |
| The state changed during the delete | `409`: "the state changed during the delete. Run the command again." | The same command |

## What Changes

Three parts, in this order:

1. **The check on `DELETE`.** `DELETE` of a workspace with resources needs `unit:delete-forced`, next to `unit:manage`. A refusal writes a denied entry. The workspace service refuses alone too.
2. **The refusal of a safe delete.** The workspace service gets `SafeDelete`. It refuses a workspace with resources, a workspace whose state the server cannot read, and a workspace with followers.
3. **`can-force-delete`.** Each workspace document has this permission, for each caller. Its value is true when the caller has `unit:manage`.

**Part 3 lands in the same pull request as the two safe-delete routes, or after them, never before.** It is the last part. OpenTofu tests only that `can-force-delete` is present, and then calls safe-delete. With the permission and without the routes, the call gets 404. The `cloud` backend of OpenTofu ignores a "not found" of a delete, so the command reports success and the workspace stays.

Shared with another change: task 2.3.2 of `write-state-version-unit-state-follows-trigger-start` (#1211) adds the two safe-delete routes and their answers. This change adds the service method that the routes call, with the refusal for resources and for followers in the service and in both stores. The sub-item of task 2.3.2 that reads the current state version and compares it again at the delete moves to this change (tasks 1.1 and 1.2 here). The project lead confirmed the split on 2026-12-22. The contract is in `design.md`.

Out of scope:

- The two safe-delete routes and their answers (#1211, task 2.3.2).
- The capability flag for the button "create destroy change order" of the console. It stays on #925.
- A stored count of the resources of a workspace. The delete reads the current state.

## Usability

- A maintainer who deleted a workspace with resources before now gets a refusal. The release notes say it.
- The backend `remote` always sends `DELETE`, with and without `-force`, and does not read `can-force-delete`. So a maintainer who deletes a workspace with an encrypted state through `backend "remote"` gets the 403 also with no `-force`. The guide says so.
- The fixed text of go-tfe is also the text for an encrypted state. The guide says so, because the server cannot change the text (ADR 153 decision 10).

## What main already does

Read on main at 59ab2ca:

- `internal/api/tfe/workspaces.go` `deleteWorkspace` checks `unit:manage` and calls `workspace.Service.Delete`. It does not look at the state.
- `workspacePermissions` in the same file has no `can-force-delete`. Proof: `rg -n 'can-force-delete|actions/safe' internal/api/tfe` prints nothing.
- `DeleteWorkspace` of the store refuses a locked workspace and one with a pending state version, in its transaction. It does not compare the current state version, so a run that ends between a count and the delete is not seen.
- `workspace.IsClientEncrypted` finds a state that OpenTofu encrypted on the client.
- `identity.ActionUnitDeleteForced` exists, and no built-in role below `admin` holds it. `internal/api/pulumi/pulumi.go` `forceDelete` is the same check for a stack.
- `DeleteWorkspace` of both stores checks followers with the mode `triggerstore.ForcedDelete`, so it records them and never refuses. The mode `NormalDelete` exists and refuses with `dependency.ErrHasDependents`.
- `tofuStateResources` counts a state with no `resources` member as empty, so it cannot answer whether a workspace is empty.
- The answer for a locked workspace holds the text of the error, which has the name of the workspace.
- `docs/guides/deleted-units.md` says that the delete of a workspace does not check `unit:delete-forced` in this version.

## ADR check

The chains come from `docs/adr/INDEX.md`.

- **ADR 309 decision 3 (owner-tagged).** Quote: "by default, a delete of a unit that still has resources is blocked", and "An explicit override needs a separate permission". Effect: parts 1 and 2 do this for a workspace. Conflict: none.
- **ADR 153 (no decision has the owner tag). Changed by: ADR 210 (route paths and `server:` actions), ADR 213 (extends decision 4), ADR 248 (decision 4), ADR 309 (decision 9).** None of them changes decision 10.
- **ADR 153 decision 10.** Quote: "The workspace resource always has the permission `can-force-delete`, for every caller. Its value is true when the caller has `unit:manage`, else false." Quote: "Safe-delete of a workspace whose current state version is opaque answers 409 as if the state held resources, unless the workspace has no state version." Quote: "The detail never names a unit, and never holds the name of the workspace: it names the console page by the workspace ID only." Quote: "For resources and for dependents, the detail says which of the two it is, and names the dependents route and the console page of the workspace." Effect: parts 2 and 3 follow the text, and the details in `design.md` have these parts. Conflict: none.
- **ADR 153 decision 18 (not owner-tagged).** Quote: "A forced delete needs `unit:manage`, as a delete does, and has no separate action now." ADR 309 decision 3 is later and owner-tagged, and asks for the separate permission. Main already follows ADR 309 for a stack. Conflict: none, the later decision applies.
- **ADR 25 decision 5 (not owner-tagged). Changed by: ADR 35, 41, 44, 153, 213, 239, 254 and 307; only ADR 153 extends decision 5.** The TFE-compatible API keeps its wire shape. The change adds one member that go-tfe knows. Conflict: none.
- **ADR 250 (owner-tagged).** The handler, the service and the store each refuse alone, and each guard has a removal test. Conflict: none.

## Open questions

none

Considered and answered:

- Does an encrypted state need the override on `DELETE`? Yes. The server cannot show that it holds no resources, and main counts a stack that it cannot read as one with resources.
- Is `can-force-delete` false for a caller without `unit:delete-forced`? No. ADR 153 decision 10 ties the value to `unit:manage`, and OpenTofu does not read the value.
- Which action has the audit entry of a delete with no resources? `unit:manage`, as for a stack.
- Do data sources count? No. A data source is read, not managed. Only entries of `resources` with the mode `managed` and at least one instance count.
- Does a deposed instance count? Yes. It is an object that still exists and that the next apply destroys.
