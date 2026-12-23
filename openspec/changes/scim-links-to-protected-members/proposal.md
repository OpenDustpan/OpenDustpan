Issue: #4129

## Why

The change `scim` refuses a link to a person with protected rights. So an administrator who leaves keeps the access until a person disables the account by hand. The connection lists the person and sends a critical notification, but nobody can approve the link.

This change adds an approval of such a link. It waits for a decision of the owner. Nobody builds it before the answer.

## What changes

- A create for a person with protected rights answers 201 and makes a pending link. The connection lists it.
- A person whose reach covers the protected rights confirms or refuses the link.
- Until the confirmation, no SCIM write reaches the principal. The server stores a termination over a pending link, sends one critical notification, and applies the termination at the confirmation.

Out of scope: a termination that applies with no confirmation. See option B.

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
- Conflict: yes. When a link waits, decision 22 stops the link, and decision 19 needs the disable at once. The ADR does not say which one wins. The owner decided the decisions of this ADR, so the owner answers.

## Open questions

1. (Owner) A provider terminates a person with protected rights, and nobody confirmed the link. What does the server do?
   - **A (recommended).** The termination waits for the confirmation. A critical notification goes out at once. A stolen SCIM token cannot disable an administrator that nobody gave to the provider. A person who left keeps the access until a person acts.
   - **B.** The termination applies at once, as decision 19 says. A person who left loses the access at once. A stolen SCIM token can disable each administrator but the break-glass accounts.
   - **C.** No approval exists. The refusal of the change `scim` stays.

   The answer goes into an ADR before this change is built.
