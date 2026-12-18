---
version: 1
---

Issue: #2928.

## Why

**Persona: site administrator.** The group API answers `protected: true` or `false` only. The administrator cannot see which grant makes a group protected, so the administrator cannot explain the flag or remove its cause. The rule "a user can ask why the platform did something" in `CLAUDE.md` ("No magic") asks for the cause.

What main already does, and what this change fixes:

1. `IsSensitive` has callers on main (`pkg/access/roles.go`). The reach check `Reach.protected` in `pkg/access/reach.go` still repeats the rule `sensitiveFamily(family) && !readOnlyServer(action)`.
2. The group list already checks one page with one `ProtectedGroups` call and keeps the reads of the walks. The cost of a page is bounded on main.
3. The identity provider limit is enforced on main: the group claim applier refuses an add to a protected group, and the guide says so.
4. The table of sensitive actions in `docs/guides/principals-and-groups.md` misses nine actions of `SensitiveActions()`, and the read-only list misses `server:read-first-administrator`. No test compares them.

## What Changes

- `GET /api/server/groups` and `GET /api/server/groups/{id}` add the field `protectedBy`: the grant ID, the sensitive action, the object, and the act-as path (`actAs`) of one grant that makes the group protected. It is `null` for a group that is not protected.
- The reach walk records, for each action, the grant that gives it and the act-as path to the holder of the grant. Of several grants, the server names the grant with the shortest act-as path, then the lowest grant ID.
- `Reach.protected` calls `IsSensitive`: the rule is in one place.
- `pkg/access` adds `Reach.ProtectedBy` and `GroupReaches`. `ProtectedGroups` and `Protected` keep their behavior.
- The guide lists each action of `SensitiveActions()`, and a test fails when the guide and the code differ.

Upgrade path: none. The field is new, and no tag shipped the group API without it.

## ADR check

- ADR 70 decision 13: the rule for a protected group does not change. This change shows the cause only.
- ADR 17: the cause is in the REST API.
- No conflict with an accepted ADR.

## Open questions

none
