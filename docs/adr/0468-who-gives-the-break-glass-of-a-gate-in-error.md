# 468. Who gives the break-glass of a gate in error

Status: accepted · 2026-12-22. Decided by the project lead (PM). The owner has not reviewed it yet

Changes:

- Extends ADR 70 decision 2: a site administrator does not hold the two
  break-glass actions of a gate in error, so the check can refuse it.
- Changes ADR 230 decision 2: two built-in roles hold the two break-glass actions.

## Context

ADR 230 decision 2 says that the two break-glass actions of a gate in error,
`namespace:break-gate-error` and `installation:break-gate-error`, are in no
built-in role. A person can give only the actions that the person holds. So
only the bootstrap administrator could give them. With `freshAuthEnabled` on
(ADR 385), the server refuses the bootstrap token for a grant. An installation
with that setting on could not make the first grant.

The same check guards a revoke, and the disable or the delete of a principal. A
test showed that a site administrator could not revoke such a grant, and could
not disable the person who held it. Only the bootstrap token could take the
emergency right away.

ADR 230 decision 2 has no owner tag on this part.

## Decision

1. **Two built-in roles (PM, 2026-12-22).** `gate-breaker` holds
   `namespace:break-gate-error` only. `installation-gate-breaker` holds
   `installation:break-gate-error` only, and is granted on the installation. One
   role with both actions could not be granted on one namespace.
2. **An administrator does not hold the pass (PM, 2026-12-22).** `admin`,
   `installation-operator`, `account-administrator` and `site-administrator`
   leave the two actions out.
3. **A visible action to give it (PM, 2026-12-22).** The action
   `installation:grant-gate-breaker` allows its holder to give and take away the
   two actions without holding them. Of the built-in roles, only
   `site-administrator` holds it. It covers these two actions and no other. It
   is not a pass. The holder still needs the action that the change itself
   needs, for example `namespace:manage-access`.
4. **The fresh step stays (PM, 2026-12-22).** The grant needs the fresh step of
   each other grant, when `freshAuthEnabled` is on (ADR 385 decision 2).
5. **A self-grant is allowed and marked (PM, 2026-12-22).** A site administrator
   can give the role to themself. An installation with one administrator needs
   that in an emergency. The audit entry of the grant marks a self-grant, and
   the access review shows it. The entry of a role update names the actions that
   it gives and takes away, and marks an update that gives an action to its
   author.

## Alternatives

- `site-administrator` holds the two actions, as it holds
  `namespace:break-freeze`. It needs no new rule. But each site administrator
  then has the pass all the time, with no recorded step before it.
- A hidden exception in code for the name of a role. A person could not see who
  has the right, and could not revoke it.

## Consequences

- The value of the separate role is one more recorded step. It is not a second
  person, because of decision 5.
- A person who adds themself to a group that holds the role gets the pass too.
  The audit entry of the membership names the person who made the change and the
  new member. It has no mark of a self-grant.
- The mark of a self-grant is a help for the reader and no control. The server
  reads the groups of the granter before the write. The access review compares
  the names of the maker and of the holder.
- A site administrator does not cover the reach of a person or a service
  principal that holds one of the two actions. ADR 70 decision 2 says that a
  site administrator holds every action, so that this check always passes. That
  sentence is not true since ADR 230 decision 2, and the new roles make
  the case more common. The checks of the reach refuse then, for example a new
  token of that service principal, or a password reset or an unlock of that
  person. The refusal is on purpose: the change lets the caller act as the
  holder, and so get the pass with no grant. The rule of ADR 70 decision 2 stays.
  The way out is to revoke the grant first. The refusal names that grant to a
  caller who can revoke it with an own grant, when the revoke alone is enough.
- The change of the identity provider trust of a group is no such case. A holder
  of `installation:grant-gate-breaker` can change it for a group that has a grant
  of the two actions. The server refuses the trust when the members reach one of
  the two actions on that object as a service principal, also when the group has
  a grant of it. No grant of the group shows that path.
- A service principal cannot ask for a pass: the server gives one only to a
  person in a console session. The checks of the reach are one more layer.
- A person with the role `admin` on a namespace can make a token for a service
  principal of that namespace, also when that principal holds `gate-breaker`. A
  site administrator can give themself that role. The grant is recorded, and the
  token gives no pass.
- `namespace:break-gate-error` is a data action, so `gate-breaker` is not a
  protected role. An identity provider can add a member to a group with the
  role, as to a group with the role `admin`. The provider then decides who holds
  the pass, so the guide recommends a direct grant to a person.
  `installation-gate-breaker` is a protected role.
