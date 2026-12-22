---
version: 1
---

Issue: #1008.

## Why

**Persona: namespace administrator.** A namespace administrator gives a team
access to some profiles of a namespace and not to the others. For example,
the team that owns the payments services gets `profile:write` on the profile
folder `payments`, and one release engineer gets `profile:open` on one
profile. Today each profile action is checked on the namespace, so the only
grant that reaches a profile is a grant on the whole namespace.

The user path this change must make work:

1. **API, read the profile.** `GET /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}`
   returns the profile with its `prf-` ID.
2. **API, grant.** `POST /api/server/namespaces/{namespace}/profiles/{profileID}/grants`
   or `POST /api/server/namespaces/{namespace}/profile-folders/{folder}/grants`
   with `{"subject": ..., "role": ...}` stores the grant. The grant object is
   `profile/<namespace>/<prf-ID>` or `profile-folder/<namespace>/<folder>`.
3. **API, use.** The holder reads, writes or opens that profile, or each
   profile in the folder, and gets `403` on the other profiles of the
   namespace.
4. **Rename.** A rename of the profile keeps the grant, because the object
   names the ID.
5. **Docs page.** The security model guide, the roles and grants guide and
   the profiles API reference name the two object forms.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The grant route gets a profile name in place of the ID. | `400`: the path names a profile by its `prf-` ID. | `GET /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}` |
| The profile of a grant does not exist or is deleted. | `404`: the profile does not exist. | `GET /api/dustpan/v1/namespaces/{namespace}/profiles` |
| The folder name is not a folder name. | `400`: the object reference is not valid. | `GET /api/dustpan/v1/namespaces/{namespace}/profiles` |
| A holder of a grant on one profile lists the profiles. | `403`: the list needs `profile:read` on the namespace. | `GET /api/dustpan/v1/me/access?object=profile/<namespace>/<prf-ID>` |

Evidence for the claims above:

- Main checks each profile action on the namespace. Proof:
  `internal/api/profile/routes.go` `resolveNamespace` says "Profile actions
  are checked on the namespace: no grant on a single profile exists yet", and
  `pkg/profile/service.go` `require` authorizes `identity.NamespaceObject(ns)`.
- Main has no profile object form. Proof: `git grep -n -F 'profile-folder' origin/main -- pkg internal`
  matches 0 lines, and `git show origin/main:pkg/identity/identity.go | grep -c IsProfile` prints 0.
- The gate scope key of a profile names the profile by name. Proof:
  `pkg/gate/scope.go` `ProfileScope(ns namespace.Name, name string)` says "the
  name is 1 to 300 bytes of valid UTF-8".
- The form `<ns>/<collection>` takes any text with one `/` and no `:`. Proof:
  `pkg/identity/identity.go` `ParseObject` calls `parseCollectionObject` when
  `!strings.Contains(s, ":") && strings.Contains(s, "/")`, and a collection
  name holds no `/` (`ident.Valid`).

## What Changes

- `pkg/identity`: the object kinds profile (`profile/<namespace>/<prf-ID>`) and
  profile folder (`profile-folder/<namespace>/<folder>`), with their
  constructors, accessors and `ParseObject` branches. A form with one `/`
  stays a collection.
- `pkg/access`: the kinds `profile` and `profile-folder`, the folder
  port, the chain profile, folder, namespace, installation, the
  liveness of a grant on a profile, the role check and the manage-access
  action of the two kinds, the reach and the access review.
- The stores: the folder read inside the transaction of a grant write, in
  both dialects. No schema change: the grants table keeps the object and the
  kind as text, and the target of a profile grant is its wire form.
- `pkg/dustpan`: the folder port over the profile store, for the authorizer
  and the reach.
- `internal/api/server`: the grant routes of a profile and of a profile
  folder.
- `internal/api/profile` and `pkg/profile`: each route on one profile
  resolves `profile/<namespace>/<prf-ID>`, and the service checks each
  action on one profile on that object.
- `pkg/gate`: the scope key of a profile names the `prf-` ID.
- Docs and an e2e step.

Out of scope:

- A list of profiles for a holder of grants on single profiles: a list keeps
  `profile:read` on the namespace.
- The access review of a profile folder: it answers `400` until the export can
  list the profiles of a folder.
- The rest of the gate model.

## Usability

- A grant route takes the `prf-` ID, not the name. The person reads the ID
  from the profile first. The error names the read.
- A holder of a grant on one profile cannot list the profiles of the
  namespace. The person reads the profile by its name or ID.

## What main already does

- Each route of the profiles API checks its action on the namespace.
  (`internal/api/profile/routes.go`, `resolveNamespace`)
- The service checks each action on the namespace. (`pkg/profile/service.go`,
  `require`)
- A grant on a collection keys on its stable ID, and a grant on a unit keys on
  its stable ID. (`internal/store/sqlite/access.go`, `targetOf`)
- A rename of a profile keeps its ID. (`pkg/profile/store.go`: "A deleted
  profile keeps its ID and its revisions, and frees its name.")

## ADR check

**ADR 313: Grant expiry, declared edges, profile objects and operator imports**
(owner-tagged: decision 3).

- Decisions that apply: 3 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The owner said: \"Profile authorization object (future): keyed by profile ID: profile/<namespace>/<prf-ID>\". The owner said also: \"folder grants profile-folder/<namespace>/<folder>\"."
- Effect: the change adds exactly these two forms.
- Conflict: none.

**ADR 203: Opening a profile** (not owner-tagged for decisions 11 and 12).

- Decisions that apply: 11 (current), 12 (changed by ADR 210).
- Changed by: ADR 210 changes decision 12; ADR 222, 225, 241, 286, 300, 353, 392, 413. Chain to the end: ADR 210, 222, 225, 241, 286, 300, 353, 392, 413.
- Current rule: this ADR, with ADR 210, 222, 225, 241, 286, 300, 353, 392, 413.
- Quote: "`profile:read` | the profile, or the namespace for a list"
- Quote: "`profile:write` | the namespace for a create, else the profile"
- Quote: "for example a grant of `profile:write` on one profile folder to a team"
- Quote: "`{profile}` is one path segment that holds the profile name or its `prf-` ID."
- Effect: a create and a list stay on the namespace; each other action is on the profile.
- Conflict: none.

**ADR 202: Secrets, revisions, tags, change approvals and rotation of profiles**
(not owner-tagged for decision 9).

- Decisions that apply: 9 (current).
- Changed by: ADR 222, 224, 225 change decisions 6 and 7; ADR 341 changes decision 2. Chain to the end: ADR 222, 224, 225, 341.
- Current rule: this ADR, with ADR 222, 224, 225, 341.
- Quote: "The first segment of a 2-segment name is a **profile folder**"
- Quote: "**Rename** keeps the ID."
- Effect: the folder of a profile is the first segment of its name, read at each decision.
- Conflict: none.

**ADR 224: Gates at fixed decision points** (owner-tagged: decision 1).

- Decisions that apply: 1 (changed by ADR 317, extended by ADR 313).
- Changed by: ADR 313 extends decision 1; ADR 317 changes decision 1; others change other decisions. Chain to the end: ADR 241, 286, 313, 317, 335, 342, 353, 354, 377, 395.
- Current rule: this ADR, with ADR 241, 286, 313, 317, 335, 342, 353, 354, 377, 395.
- Quote: "`profile/<namespace>/<profile>`. Each variable segment is percent-encoded"
- Effect: with ADR 313 decision 3, the `<profile>` segment is the `prf-` ID.
- Conflict: none.

**ADR 362 and ADR 391: stable IDs** (owner-tagged).

- Decisions that apply: ADR 362 decision 1 (current); ADR 391 decision 2 (current; ADR 393 supersedes decisions 1 and 3 only).
- Quote: "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it."
- Quote: "A name never decides a match, a grant or a rule."
- Effect: the grant object and the gate key name the `prf-` ID. The folder is a name and not an entity: it has no ID, and a grant on a folder follows the name, as the owner decided.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Which action manages the grants on a profile or a folder? No action
  `profile:manage-access` exists in ADR 203 decision 11. The grant routes take
  `namespace:manage-access`, checked on the profile or the folder, so the
  namespace administrator grants, and the escalation check still holds.
- What does a grant on a deleted profile give? Nothing: the chain of a profile
  that is not live leaves the profile and its folder out.
- Can a profile grant leak into a list scope? No: a scope holds no set of
  profiles, and a grant on a profile adds nothing to it.
- What does the reach of a principal do with a profile grant when no profile
  port is wired? It fails, so that a cover check never reads a reach that is
  too small.
- Does `profile/x` or `profile-folder/x` change meaning? No: a form with one
  `/` stays a collection of the namespace `profile` or `profile-folder`.
- Does the gate key need compatibility code? No: no tag shipped a gate on a
  profile.
- Does the import check of another open change read the right object? That
  change is not on main. Once it is, its check of the imported profile uses
  the object of the imported profile.
