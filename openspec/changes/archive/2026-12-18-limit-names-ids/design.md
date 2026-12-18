## Context

The Cedar request of an access limit and of a gate held the subject of the principal and the names of its groups. Both are labels that a person can reuse for another entity.

## Decisions

1. **ID only in policy text (stable-ID rule of ADR 362 decision 1).** `OpenDustpan::Principal::"<principal ID>"` and `OpenDustpan::Group::"<group ID>"`. ADR 223 decision 4 as written names the principal by subject. ADR 362 already changes it for groups. This change applies decision 1 of ADR 362 to the principal entity in the same way, and records it here. The project owner sees the change in the pull request; the text of ADR 223 is not edited by this change.
2. **A principal with no record.** The bootstrap administrator has no principal record and so no stable ID. The Cedar principal ID is its subject then (`Subject.PolicyPrincipal`). The server sets this subject; no person chooses it. This is a rule of the code and the guide of the gates documents it.
3. **Groups.** `groupsOf` returns the sorted stable IDs of the active groups. `LimitLiftedBy` reads IDs. A rename lifts nothing, so the reader answers it before it reads any limit.
4. **Save check.** `PUT .../access-limits/{id}` reads each group ID in the text and refuses an ID that no group has. The check runs after the reach check, so a caller that may not manage groups cannot probe which IDs exist.

## Risks

- A limit that names a principal ID that no principal has would match no one. The save refuses it with `gate.invalid`: the handler reads each principal ID of the text with `principal.Service.GetPrincipal`, as it reads each group ID. A stored row that no save wrote, for example from a restore, still matches no one at evaluation: the forbid holds for no principal, and an exemption exempts no principal.
- Gates share the Cedar request, so a gate condition that names a group must name its ID too.
