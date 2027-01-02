Issue: #4129

## Why

The change `scim` refuses a link to a person with protected rights. So an administrator who leaves keeps the access until a person disables the account by hand. The connection lists the person and sends a critical notification, but nobody can approve the link.

This change adds an approval of such a link. ADR 491 accepts option A with immediate escalation.

## What changes

- A create for a person with protected rights answers 201 and makes a pending link. The connection lists it.
- A person whose reach covers the protected rights confirms or refuses the link.
- Until the confirmation, no SCIM write reaches the principal. The server stores a termination over a pending link, sends one critical notification, and applies the termination at the confirmation.

Out of scope: a termination that applies with no confirmation. Option B would let a stolen token claim an administrator.

Depends on the change `scim`.

## Usability

- The provider sees a normal create, so its sync does not show an error for each administrator.
- One request confirms at most 100 links. The list shows the groups, and whether the person signed in through the provider before.
- After the confirmation, the provider can disable the person at once. The answer says so.

## What main already does

- Main has no SCIM route, no port and no token of the kind `scim`. Proof: `rg -n 'KindSCIM|/scim/' pkg internal --glob '*.go'` gives no line.
- `access.ReachOf` gives the reach of a principal, with its direct grants, its groups and its act-as paths. (`pkg/access/reach.go`)

## ADR check

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (not owner-tagged; changed by ADR 142, 210, 216, 222, 227, 245, 306, 320, 321, 332, 354, 369, 372, 388 and 403).

- Decision 19: "A termination applies at once. When the identity provider deactivates a user, or sends a SCIM `DELETE` for it, the server disables the user at once, as ADR 55 decision 9 says."
- Decision 22: "Account linking is a protected action too."
- Conflict: none under ADR 491. The owner chose A with independent approval and escalation. Option C could lose the termination entirely. Apply a waiting termination atomically with confirmation, subject to the last-administrator guard.

## Open questions

none
