Issue: #5238.

## Why

**Persona: operator.** An operator reads the access review of a housekeeping principal to see what one automatic task may do. Each housekeeping principal must hold only the grants of its own purpose.

A person with `server:manage-groups` could add a housekeeping principal to a group. The membership gave the principal the grants of the group, which has the same effect as a grant out of its purpose. The principal service refused only the kind `agent` (`pkg/principal/service.go`, `Service.AddMember`), and the stores refused only a principal of a namespace.

## What Changes

- NEW: `principal.RefuseHousekeepingMember(id, subject)` and the sentinel `principal.ErrHousekeepingMember`. The rule refuses a principal whose ID starts with `prn-housekeeping-` or whose subject starts with `housekeeping:`, in any case. The error wraps `ErrReservedSubject` too.
- The route `POST /api/server/groups/{id}/members` refuses the ID of the request before any read: `400` with the code `principal.reserved-subject`, and a denied audit entry on the membership.
- `principal.Service.AddMember` refuses the principal before the store write and writes a denied audit entry with the cause "a housekeeping principal holds no membership". When the store refuses the write as a housekeeping membership, the service writes the same denied entry.
- The SQLite and PostgreSQL stores refuse the membership in the transaction of the write, before the check and the insert. The transaction writes nothing.
- The guide `docs/guides/principals-and-groups.md` names the refusal.

No new error code. No schema change.

## Usability

The answer names the principal and says that a housekeeping principal cannot be a member of a group. The guide sends the operator to the access review of the principal.

## What main already does

- `pkg/principal/service.go`, `Service.AddMember`: refuses the kind `agent` and writes its denied entry with `Service.refuse`.
- `internal/store/{sqlite,postgres}/principals.go`, `groupAndPrincipalExist`: refuses a principal of a namespace in the transaction.
- `pkg/principal/housekeeping.go`, `IsHousekeepingSubject` and `HousekeepingPurpose.ID`: the subject prefix and the IDs of the housekeeping principals.
- `internal/api/server/audit.go`, `changeOutcome`: an error that wraps `ErrReservedSubject` gets a denied entry from the route.
- The claims of a sign-in, SCIM and LDAP refuse each service principal before a membership write (`ErrNotSignInTarget`), so a directory cannot add a housekeeping principal.

## ADR check

**ADR 370: Housekeeping principals replace the namespace service principal** (owner-tagged (all decisions)).

- Decisions that apply: 2 (current), 3 (current, amended by ADR 394).
- Quote: "The install step and each namespace creation write the grants of each housekeeping principal as stored grants, with a creator and a time."
- Effect: a membership is a way to hold grants that the install did not write. The refusal keeps the grants of each housekeeping principal to those of its purpose.
- Conflict: none.

**ADR 250: Defense in depth for security code** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current).
- Quote: "Each layer must stop the attack alone, without help from the others."
- Effect: the route, the service and each store refuse alone, each with its own test and a mutation check.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Which error code? The existing `principal.reserved-subject`: a housekeeping principal is a record that the server makes and keeps, which that code already covers. The issue asks for no new code.
- Part 3 of `housekeeping-principals` or a new change? A new change: part 3 is not built, and this fix is a bug fix that the issue allows in a new small change.
- Does the directory sync path need the check? No new check: it refuses each service principal before the write, and a test of a deeper guard could not reach it.
