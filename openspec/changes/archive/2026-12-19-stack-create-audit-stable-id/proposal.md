Issue: #1038.

## Why

**Persona: namespace administrator.** A namespace administrator reads the audit log to see who made a stack and who changed its tags.

The user path:

1. **CLI.** `pulumi stack init` sends `POST /api/stacks/{org}/{project}`. `pulumi stack tag set` sends `PATCH /api/stacks/{org}/{project}/{stack}/tags`.
2. **API.** `GET /api/dustpan/v1/audit?organization=<namespace>`.
3. **Docs page.** `docs/guides/collections-and-placement.md`, "A new Pulumi stack".

Evidence on main (the issue text is older than the code):

- A create writes an entry: `internal/api/pulumi/placement.go` `stackPlacement` builds a `changeEntry` with the action `collection:create-unit`, and `internal/store/{sqlite,postgres}` `CreateStackPlaced` appends it in the transaction of the create (`inFencedAuditedTx`).
- A tags PATCH writes an entry: `internal/api/pulumi/pulumi.go` `updateStackTags` passes a `changeEntry` with `unit:manage` to `stack.Service.UpdateTags`, and the store appends it with the changed keys. The conformance cases in `pkg/store/storetest/tags_audit.go` (`testUpdateTagsAppendsChangeEntry`, `testUpdateTagsRefusedEntryChangesNothing` and more) cover it.
- The gap: the entry of a create has no `objectId`. A new conformance case found it: `entries after a placed create = [{... Action:collection:create-unit Object:stack:acme/web/prod ... ObjectID: ...}]`. After a rename, the entry no longer names the stack.

| Error | What the person sees now | The command that helps |
| --- | --- | --- |
| A stack is renamed after its create | The create entry names only the old stack name, with no stable stack ID. | `GET /api/dustpan/v1/audit?organization=<namespace>` |

## What changes

- The stack service sets the stable stack ID on the create entry, and both stores set it from the stack that they write.
- A conformance case proves that a placed create appends one `change` entry with the stable stack ID and that a refused create appends none.
- The docs page names the entries of a create and of a tags change.

## ADR check

- ADR 391 (owner): "A stored reference to an entity is its stable ID." The entry now holds the stable stack ID. No conflict.
- ADR 60 (audit log port): the entry commits with the change. Unchanged.

## Open questions

none

## Considered questions

- The tags PATCH already has its entry with the changed keys and conformance cases, so this change adds nothing there.
- Where to set the ID: the service makes the ID, and the store writes the stack; both set it so that a new caller of the store cannot write a create entry with no ID.
