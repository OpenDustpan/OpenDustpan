---
version: 1
---

Issue: #925 (part 1 of 2: the action and the Pulumi path).

## Why

**Persona: namespace administrator.** A Namespace administrator wants a stack that still manages resources never to leave the server by mistake. Today `pulumi stack rm --force` deletes such a stack for any caller with `unit:manage`, so a maintainer can drop the record of live resources.

The user path this change must make work:

1. **CLI.** A maintainer runs `pulumi stack rm --force` on a stack with resources. The CLI prints a 403 that names `unit:delete-forced`. The stack stays.
2. **API.** The audit log of the namespace holds a denied entry with the action `unit:delete-forced`.
3. **CLI.** An admin runs the same command. The stack is deleted, and the audit entry has the action `unit:delete-forced`.
4. **Docs page.** "Delete a stack that still has resources" in `docs/guides/deleted-units.md`.
5. **Console.** Out of scope (console repository).

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A forced delete of a stack with resources without the action | `403`: "the stack still manages resources. A forced delete needs the action unit:delete-forced. Run pulumi destroy first, or ask an administrator for the action." | `pulumi destroy` |

Evidence for the claims above:

- The owner decided the guard and the separate permission: `docs/adr/0309-bulk-actions-batch-records-and-the-delete-guard.md` decision 3.
- Main deletes with force for `unit:manage`: `internal/api/pulumi/pulumi.go` `deleteStack` calls `h.stacks.ForceDelete` with no other check, and the route needs `unit:manage` only.
- No action exists for the override: `rg -n 'delete-forced' pkg internal` on main gives no hit.

## What Changes

- Add the action `unit:delete-forced` (object: a unit, family: data). No built-in role below `admin` holds it, as for the other override `unit:write-forced`.
- `stack.Service.HasResources` reports whether the latest checkpoint manages resources (an unreadable checkpoint counts as one with resources).
- The Pulumi handler checks `unit:delete-forced` for a forced delete of a stack with resources, writes a denied entry on a refusal, and names the action in the audit entry of the delete.
- `stack.Service.ForceDelete` refuses a stack with resources with `ErrDeleteOverride` unless the audit entry names `unit:delete-forced` (a second layer).
- Docs and the e2e step.

Out of scope (part 2 of #925, the next change):

- The OpenTofu path: the TFE safe-delete action and `can-force-delete`, and the check of `unit:delete-forced` on `DELETE` of a workspace with resources. The server keeps no resource count of a workspace on main, so that part needs its own store work. The guide says that this version does not check the action for a workspace.
- The capability flag for the console's "create destroy change order" button.

## Usability

- A maintainer who used `pulumi stack rm --force` before now gets 403 for a stack with resources. The message names `pulumi destroy` and the action.

## What main already does

- `pulumi stack rm` without `--force` refuses a stack with resources with the text that the CLI reads. (`internal/api/pulumi/pulumi.go` `hasResourcesMessage`)
- The stack service counts the managed resources of the latest checkpoint. (`pkg/stack/stack.go` `deleteGuard`)

## ADR check

- **ADR 309 decision 3 (owner-tagged).** "The owner said: "by default, a delete of a unit that still has resources is blocked". The owner said also: "An explicit override needs a separate permission"." and "(PM, for the owner): the `force` path of the Pulumi CLI must still pass the check of that permission. The implementation adds an e2e step for it." Changed by: none. The change adds the permission and the check on the force path, with the e2e step. No conflict.
- **ADR 153 decision 9 (not owner-tagged), changed by ADR 309.** "`DELETE` without `force` keeps the delete guard for resources: 400 with the message `Bad Request: Stack still contains resources.`, exactly as now". The change keeps it. The forced path now needs the override (ADR 309 changes decision 9). No conflict.
- **ADR 210 decision 7 (not owner-tagged).** "An action has two parts and one colon." `unit:delete-forced` follows it and the name of the other override, `unit:write-forced`. No conflict.
- **ADR 250 (owner-tagged).** The handler and the service each refuse alone; each guard has a removal test. No conflict.

## Open questions

Open questions: none.

The questions considered:

- The name of the action: no ADR names it. `unit:delete-forced` follows ADR 210 decision 7 and the name of the one other override action, `unit:write-forced`.
- Which roles hold it: ADR 309 asks for a separate permission. A role that holds `unit:manage` already deletes a stack with no resources; if it also held the override, the permission would not be separate. The override `unit:write-forced` is in the data family with no role below `admin`; this change does the same.
- Which forced deletes need it: only a stack with resources, as ADR 309 decision 3 says. A forced delete of an empty stack (for example past a follower) keeps needing `unit:manage` only.
