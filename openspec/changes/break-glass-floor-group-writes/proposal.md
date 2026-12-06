---
version: 1
---

Issue: #623.

## Why

**Persona: site administrator.** A site administrator must recover an installation when the identity provider fails. A break-glass account works when it holds an admin-role grant directly or through an active membership of a group that holds the grant. The change keep-two-working-break-glass guards disable, delete and restore. The change break-glass-floor-other-writes guards the revoke of a grant. Two group writes can also take a break-glass account out of work and leave fewer than two working paths: the removal of a member from a group that holds the grant, and the deletion of such a group. Main guards these two writes only against the loss of the last site administrator. This change puts the floor of two on them (lead, 2026-12-06, review of #4875).

The user path this change must make work:

1. **API.** The site administrator removes a person from a group, or deletes a group, as before, when two working break-glass accounts stay.
2. **API.** The site administrator tries a removal or a deletion that would leave fewer than two working paths. The server answers 409 with the live count and does not change the data.
3. **Docs page.** The site administrator reads in the guide for break-glass accounts that a group removal and a group deletion keep the floor of two, and that a direct grant to each break-glass account avoids this refusal.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A removal of a member from a group lowers the count below two. | 409 with code principal.no-working-break-glass. The audit log records the refused change. | `GET /api/dustpan/v1/break-glass/accounts` |
| A deletion of a group lowers the count below two. | 409 with code principal.no-working-break-glass. The audit log records the refused change. | `GET /api/dustpan/v1/break-glass/accounts` |

Evidence for the claims above:

- ADR 70 decision 24 requires that the server refuses each change that leaves fewer than two working paths. Proof: ADR 70 decision 24, and issue 623.
- Owner decision, 13 Nov 2026 (queue P19), item 17: every change other than disable, delete and the sweep keeps the floor of two. Proof: the quote in "Owner decisions that apply".
- The count reads grants held through an active group membership. Proof: `internal/store/postgres/queries.sql:1964 (query CountWorkingBreakGlassPrincipals)`, which joins the membership with `m.removed_at_ms IS NULL AND m.state = 'active' AND pg.deleted_at_ms IS NULL`.
- The two writes end memberships and run no floor count. Proof: `internal/store/postgres/principals.go:533 (func DeleteGroup)` and `:667 (func RemoveMember)`, which run guardSiteAdministrator only.

## What Changes

- A guard in the write transaction of `DeleteGroup` and `RemoveMember` of the principal store, in the SQLite and the PostgreSQL adapter. The write counts the working break-glass accounts before and after its own change, in its own transaction, with NewBreakGlassWrite and Enforce of the change break-glass-floor-other-writes.
- The rule is the one of ADR 70 decision 24: a write is refused when it lowers the count and the count after it is below FloorWorkingPaths (2). A write that does not lower the count is never refused, also when the count is already below two.
- The count runs only when the group holds a current grant that makes a break-glass account work (installation site-administrator or account-administrator, or the role admin on a namespace) and a break-glass person is an active member. Other removals and deletions run no count.
- The count runs for each scope where the group holds such a grant: the installation, and each namespace.
- The refusal returns ErrNoWorkingBreakGlass. The principal handlers already map it to 409 with the code principal.no-working-break-glass. No new code, action or route exists.
- Each refusal writes a separate denied audit entry after the rollback, with the action of the route and the object of the write. The write is best effort, with a log line and the failure metric on loss.
- The guide for break-glass accounts adds the two group writes to the list of the writes that keep the floor.

Out of scope:

- The removal of a membership by identity provider sync (change let-group-trust-identity-provider, which keeps break-glass members through sync).
- The delete of a principal (change keep-two-working-break-glass, which guards it).
- The revoke of a grant (change break-glass-floor-other-writes).
- The rights that a membership change needs when an access limit names the group (change group-guard-count-forbid-exemptions).

Depends on:

- break-glass-floor-other-writes

## Usability

Where the path still costs the person time or surprises them:

- A refused write costs one round trip. The 409 text names the live count and the route that lists the accounts.
- A person who removes a departed colleague from a group can get 409 although the person was never named a break-glass account in that group. The guide says why and says to add an account or a direct grant first.
- A removal or a deletion that does not touch a break-glass path never sees the guard, so the usual routes stay as fast as on main.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The service checks the group change, then calls the store. (`pkg/principal/service.go:611 (func DeleteGroup)`, `pkg/principal/service.go:718 (func RemoveMember)`)
- The port documents ErrLastSiteAdministrator for both writes. (`pkg/principal/store.go:25 (doc of Store)`, `:140 (DeleteGroup)`, `:176 (RemoveMember)`)
- The PostgreSQL adapter ends the group, its memberships and its grants in one transaction, and ends one membership in one transaction. (`internal/store/postgres/principals.go:533 (func DeleteGroup)`, `:667 (func RemoveMember)`)
- The SQLite adapter does the same. (`internal/store/sqlite/principals.go:619 (func DeleteGroup)`, `:762 (func RemoveMember)`)
- The SQL of the writes. (`internal/store/postgres/queries.sql:2116 (DeleteGroup)`, `:2120 (EndMembershipsInGroup)`, `:2135 (RemoveGroupMember)`)
- The count of working break-glass accounts reads direct and group grants. (`internal/store/postgres/queries.sql:1964 (CountWorkingBreakGlassPrincipals)`)
- The check of the last site administrator wraps both writes. (`internal/store/postgres/principals.go:984 (func guardSiteAdministrator)`, `internal/store/sqlite/principals.go:1078 (func guardSiteAdministrator)`)
- The handlers call the service, and the principal error mapping already answers 409 for the sentinel. (`internal/api/server/principals.go:1275 (func deleteGroup)`, `:1350 (func removeMember)`, `:1384 (case ErrNoWorkingBreakGlass in classifyPrincipal)`)
- The sentinel and the entry point exist. (`pkg/principal/principal.go:77 (ErrNoWorkingBreakGlass)`, `pkg/principal/breakglass.go:133 (func Enforce)`)

## Owner decisions that apply

The project owner approved these decisions on 13 Nov 2026 ("these are all approved as written"). They bind this change. Each is quoted as written.

- **Owner decision, 13 Nov 2026 (queue P19)**, Item 17: the break-glass floor: "the PM reading in build. Disable, delete and sweep stop at the last enabled account (ADR 306 d3); every other change keeps the two-working-paths floor (ADR 70 d24); first setup needs two. Reason: the stricter floor wherever the newer owner text is silent; owner ADRs 70 and 306 both kept."

## ADR check

Each quote is copied from the file in `docs/adr/`.

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (not owner-tagged).

- Decisions that apply: 24 (changed).
- Changed by: ADR 216 changes decisions 11, 23, 24 and 28; ADR 306 changes decisions 24, 25 and 26. Chain to the end: see the change keep-two-working-break-glass.
- Current rule: this ADR, with ADR 216 and ADR 306.
- Quote: "A guard keeps two working paths. The first setup cannot finish without two break-glass accounts. The server refuses each change that leaves fewer than two working paths, a restore included. It counts only an account that"
- Effect: A group removal and a group deletion are changes that can leave fewer than two working paths, so they keep the floor of two.
- Conflict: none.

**ADR 306: Break-glass: the session limit, the mass-suspension alert and the disable rules** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "Delete and sweep (owner, 2026-10-20, accepted as written for now). Delete and sweep follow the same "not the last one" rule."
- Effect: The lower floor applies to the delete of a break-glass account, its disable and the sweep only. The deletion of a group is not the delete of an account, so it keeps the floor of two.
- Conflict: none.

**ADR 216: Namespace administration and operator scope: where each installation action goes (owner)** (owner-tagged (all decisions)).

- Decisions that apply: 13 (current).
- Changed by: ADR 273 changes decision 8. Chain to the end: ADR 273, ADR 286.
- Current rule: this ADR, with ADR 273.
- Quote: "Break-glass accounts of a namespace. On OpenDustpan Cloud, the break-glass accounts of ADR 70 decision 23 are principals of the namespace with the role `admin` on it, not holders of `account-administrator` on the install"
- Effect: A group that holds the role admin on a namespace counts for that namespace.
- Conflict: none.

**ADR 403: IP allowlists hold for every credential and for break-glass, and the bootstrap token skips "require MFA"** (owner-tagged (all decisions)).

- Decisions that apply: 4 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "For ADR 70 decision 24, an IP allowlist is not a "block by a policy". The guard does not read the lists."
- Effect: The count of this change does not read the lists.
- Conflict: none.

**ADR 250: Defense in depth** (not owner-tagged).

- Decisions that apply: the layers of the guard.
- Effect: The guard has its own test for the port adapter, the service and the HTTP handler.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Which floor applies? The floor of two, from Owner decision, 13 Nov 2026 (queue P19), item 17: every change other than disable, delete and the sweep. The deletion of a group is not one of these.
- Why a new change and not a part of break-glass-floor-other-writes? Its implementation PR is in review. A new change keeps that PR small (PM call, 2026-12-06, told to the lead).
- Does the identity provider sync need the guard? No. The change let-group-trust-identity-provider keeps break-glass members through sync.
- Does a refusal need a new error code? No. The one code principal.no-working-break-glass answers 409.

Drafted by the PM from the review of #4875 and the ADRs.
