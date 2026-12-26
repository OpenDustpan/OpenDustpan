# 470. A data role on the installation protects its group

Status: accepted · 2026-12-23. Records the decision of the project owner of 13 November 2026 on issue #2924 (queue P21, item 19). Decisions 2 and 3 are of the lead

Changes:

- Extends ADR 70 decision 13: a data role on the installation makes a group protected.

## Context

ADR 70 decision 13 says that a group is protected when its reach holds a
sensitive action that is not confined to one namespace. Its list names access
management, delegation, the sign-in settings, the operator family and the
configuration of identity providers. It names no data action.

The server followed that list. A group with `admin` on the installation was not
protected. That role writes each state, reads each secret and gives roles in
each namespace. The identity provider could add a person to such a group.

The owner decided the case on 13 November 2026: "(a) such a group is protected."
The reason is "write access to every state is the highest-impact power". The
owner also said that "cloud providers keep org-wide write roles out of automatic
group sync", and that decision 13 is "read broadly".

## Decision

1. **A data role on the installation protects its group (owner, 2026-11-13).** A
   group is protected when its reach holds a data action on the installation.
   The same role on one namespace does not protect the group.
2. **A role that only reads does not protect (lead, 2026-12-23).** This is a
   reading of decision 1. The reason of the owner is about write access. The
   data actions of `viewer` and `auditor` do not protect a group. This list is
   fixed in the code. Each other data action protects. `unit:read-secrets`
   protects, because it reads each secret value. The actions that read plans,
   logs and settings protect too.
3. **A new data action protects by default (lead, 2026-12-23).** A test fails
   until somebody decides whether the new action is on the list of decision 2.

## Consequences

- The rule is in the one function that each caller uses: the flag of the group
  page, the group claims at sign-in, and the check of a token and of a trust
  rule. SCIM uses the same function when it comes.
- A person who makes a token or a trust rule for a member of such a group needs
  a reach that covers the group (ADR 70 decision 22).
- A group that the identity provider already fills keeps its members. New adds
  are refused, and a removal suspends the membership (ADR 70 decision 20). A
  person can set the trust of the group (ADR 70 decision 16).
- The roles that an agent can never hold do not change. These are the roles with
  a sensitive action or with a data action that gives access to others, for
  example `namespace:manage-access`. An agent can hold the other data actions.
- No version is released, so no stored data needs a conversion.
