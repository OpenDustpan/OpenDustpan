---
version: 1
---

Issue: #3050.

## Why

**Persona: site administrator.** An administrator deletes the principal `alice` and someone makes a new principal with the subject `alice`. A limit that exempts or forbids the old principal must not hold for the new one.

Today the server sends the subject of the principal and the names of its groups to Cedar. A limit that names `OpenDustpan::Principal::"alice"` therefore matches a new principal with the same subject. The same holds for a group that someone deletes and makes again with the same name, and a rename of a group silently changes which limits apply.

Evidence: the status comment of the issue names `principalSubjects.Subject` in `pkg/dustpan/stateguard.go` (it sets the ID to the subject and `Groups` to group names) and `askLimits` in `pkg/gate/access.go` (it sends both to Cedar). `pkg/gate/limitgroups` and `cedargo.LimitGroupDirections` compare group names.

## What Changes

- A limit and a gate name a principal and a group by the stable ID of the record. `gate.Subject` gets `PrincipalID` and `GroupIDs`; the Cedar request uses `Subject.PolicyPrincipal()` and `GroupIDs`. `Subject.ID` stays the subject, as a label in the records of a decision.
- `principal.Store.ListActiveGroupNamesOf` becomes `ListActiveGroupIDsOf`.
- `limitgroups.Reader` compares group IDs. A rename lifts no limit and no gate, because it changes a label only.
- The save of an access limit refuses a limit that names a group ID that no group has (`422`, `gate.invalid`). This closes the old fail-open: a name that no group holds named no one.
- The guide of the state write gates says that a limit names a principal and a group by ID.

Out of scope: a save check for a principal ID in a limit (the principal reader of the gate service has no read by ID; a limit that names an unknown principal ID matches no one), the other stored references that ADR 362 lists as follow-ups.

Upgrade path: none. No tag shipped a limit text, so no stored limit needs a conversion (`internal/store/AGENTS.md`).

## ADR check

**ADR 362, decision 1 (owner):** "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it. A name is a label for people only. A Cedar access policy therefore names a group by its stable ID."
- Effect: a limit names a principal and a group by ID. Conflict: none.

**ADR 223, decisions 4 and 11:** decision 4 reads "The principal is `OpenDustpan::Principal::"<subject>"` with its groups as parents." ADR 362 already changes decisions 4 and 11 for groups ("a Cedar entity for a group uses the stable ID of the group, not its name"). Its decision 1 covers the principal entity in the same way. See "Decisions" in `design.md`.

**ADR 322:** the baseline and the stored shapes change in place before the first tag. Conflict: none.

## Open questions

none

Questions considered and answered (the status comment of the issue asked two):

- Does a limit name a principal or a group by ID only, or by ID with a name alias? By ID only. ADR 362 decision 1 says a name is a label for people only, so an alias in the policy text would be a second way to name the same entity and would keep the bug. The API and the console show the name next to the ID.
- What does the save do with the old name form? A name is read as an ID. No group has that ID, so the save refuses it with `gate.invalid`. No stored limit exists before the first tag.
