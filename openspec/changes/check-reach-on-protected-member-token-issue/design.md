## Context

The token service authorizes both creation and rotation. An active membership
can change after the route authorizes the request. The grant check alone
cannot decide whether a later issue can proceed.

## Decisions

1. For the protected group check only, exclude the recipient from the
   issuer walk. ADR 70 decision 1 normally follows act-as edges. Decision
   22 can refuse only if the issuer cannot use the right under test to prove
   cover. Skip the node on every path, including a namespace edge or a
   chain. Keep all other paths. Reject an invalid ID. Never exclude the
   root for self-issue. Leave ordinary reach unchanged.
2. Read the active groups of the recipient by stable principal ID. For
   each group use `GroupReachOf` and the same classification as `Protected`.
   Compare that reach with `Missing`. Refuse a failed read or comparison.
   A grant on one principal still skips the separate installation check
   (ADR 70 decisions 2 and 32). It never skips this group check.
3. Keep the route and service checks. Require a check in both token writes.
   Run it under the installation lock before insertion or replacement.
   Read the installation setting before the lock, as for a member add.
   Read grants, roles, principals and memberships in the transaction without
   the request cache. Do not change trust rules or grant authorization.
4. Keep the existing refusal code, object visibility and audit detail.
   Include the group ID. A refused rotation leaves the old token unchanged.

## Risks and checks

| Layer | Guard | Hostile case |
| --- | --- | --- |
| Access | Exclude the node in the queue | Direct, chained, namespace and downstream paths |
| Token service | Check each protected membership | Failed group read, expired grant and late membership |
| Store | Require the check in both writes | Absent or refused check, then verify both records |
| HTTP | Keep authorization, fresh sign-in and audit | A grant on the principal alone cannot issue or rotate |

## ADR check

ADR 70 decisions 1, 2, 22 and 32 apply. "A credential issue to a principal
in a protected group is a protected action." The independent comparison
refines decision 1 only for this check. Conflict: none.
