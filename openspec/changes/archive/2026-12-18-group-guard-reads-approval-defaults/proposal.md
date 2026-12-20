Issue: #2979.

## Why

**Persona: site administrator.** A site administrator gives a person `server:manage-groups` so that the person can manage the members of groups. The group guard refuses a member change that can widen access through an access limit, a gate or an approval rule that names the group. It does not read the approval defaults. A namespace, a collection or a unit can hold an approval default whose approvers name a group by ID. A person with only `server:manage-groups` can add a member to that group, and the member becomes an approver of every change under that default. No refusal shows it.

The user path this change must make work:

1. **API.** A namespace administrator saves an approval default with an approver group: `PUT /api/dustpan/v1/namespaces/{namespace}/approval-default`.
2. **API.** A caller with only `server:manage-groups` adds a member to that group: `POST /api/server/groups/{id}/members`.
3. **Answer.** The server answers 403 and writes a denied audit entry. The refusal names the approval default by its scope and the group.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| An add to a group that an approval default names | 403: an approval default of the scope names the group, and only a site administrator can add a member. | `GET /api/dustpan/v1/namespaces/{namespace}/approval-default` |
| The server cannot read the approval defaults | 403: the server cannot read the objects that name the group, and only a site administrator can make the change. | Ask a site administrator to make the change. |

## What Changes

- `gate.Settings` gets the NEW method `ListApprovalDefaultsEveryScope`. It returns the approval default of each scope that sets one. The conformance case `approval-default-list-every-scope` lands first, and the SQL adapter (SQLite and PostgreSQL, through `gatestore`) implements it.
- `limitgroups.Reader` reads the approval defaults after the approval rules, for an add of a member only. A default whose approvers hold the ID of the group lifts. The ref has the NEW kind `approval default` and no ID, because a scope holds one default.
- `access.Service` names an approval default by its scope in the refusal. The refusal keeps the sentinel `ErrEscalation`, so the routes answer 403 and write the same audit entry as for the other kinds.
- A read error of the approval defaults fails closed: the add is refused.
- `docs/guides/principals-and-groups.md` and `docs/reference/code-rules.md` name the approval defaults.

## What the issue text says and what main does

The issue asks for hostile rows where a member removal lifts an approval default. On main, the guard reads the approval rules only for an add, because an add makes the member an approver, and a remove, a delete or a rename makes no approver. A remove can only make a requirement that no one can meet, and such a requirement denies. An approval default names its approvers in the same way as an approval rule, so this change follows the rule of main: an add lifts, a remove does not. The hostile rows are: an add to a group that a default names (refused), a remove from it (allowed on the grants check), an add to a group that no default names (allowed).

The issue asks for a port method that lists the defaults "that name a group". The method lists every default, as `Objects.ListEveryScope` lists every approval rule, and the guard filters by the group ID. So the port has one shape for both kinds.

## ADR check

**ADR 362: stable IDs** (owner). "Use the stable ID for each stored reference to an entity that a user can rename." Effect: the guard compares the group ID in `Approvers.GroupIDs`, never the name. A default that names a group only by name counts no one, as for an approval rule. Conflict: none.

**ADR 250: defense in depth** (owner). Effect: the store adapter, the guard and the service each have their own test. A read error fails closed. Conflict: none.

## Open questions

none

Questions that were considered:

- Does a remove from a group of an approval default lift it? No. See "What the issue text says and what main does".
- Does the installation hold an approval default? No. `Scope.HoldsApprovalDefault` is false for the installation, so the list holds the defaults of namespaces, collections and units.
