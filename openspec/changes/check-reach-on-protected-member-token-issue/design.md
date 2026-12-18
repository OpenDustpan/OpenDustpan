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
   the request cache. Do not change grant authorization.
4. Keep the existing refusal code, object visibility and audit detail.
   Include the group ID. A refused rotation leaves the old token unchanged.
5. Apply the same check to a trust rule. ADR 70 decision 10 gives the author
   of a rule an act-as edge, and decision 22 makes "a credential issue to a
   principal in a protected group" a protected action. A rule gives the
   tokens of its principal through the exchange. The owner rule of
   18 Dec 2026 covers every path that gives a credential for a principal,
   and every issuer, also a holder of `principal:manage-tokens` on the
   principal alone. This supersedes the earlier text "Do not change trust
   rules". The reach port of the trust rule service runs the protected group
   check before the write, on each create and on each update. The trust rule
   store takes the same check as the token store and runs it in the write
   transaction: PostgreSQL takes the installation lock that orders the grant
   and membership writes before the namespace row, and SQLite has one
   writer. A nil check fails with `ErrInvalid`. The store refuses a
   namespace principal as a group member, so no API makes this case. A
   restored backup or a row of another version can, so the check does not
   rely on that refusal.

## Risks and checks

| Layer | Guard | Hostile case |
| --- | --- | --- |
| Access | Exclude the node in the queue | Direct, chained, namespace and downstream paths |
| Token service | Check each protected membership | Failed group read, expired grant and late membership |
| Store | Require the check in both writes | Absent or refused check, then verify both records |
| HTTP | Keep authorization, fresh sign-in and audit | A grant on the principal alone cannot issue or rotate |
| Trust rule service | Check before the write, and pass the check to the store | Refusal, failed read and denial from the store check, for create and update |
| Trust rule store | Require the check in create and update, in the write transaction | Nil or refused check: no rule, no entry, the stored rule unchanged |

## ADR check

ADR 70 decisions 1, 2, 10, 22 and 32 apply. "A credential issue to a
principal in a protected group is a protected action." Decision 10: "The
author of a trust rule has an act-as edge." The independent comparison
refines decision 1 only for this check. Conflict: none.
