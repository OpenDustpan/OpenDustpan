## Context

A grant names its object in a wire form that `identity.ParseObject` reads.
The authorizer reads the grants on the chain of an object: the object and
each object that holds it. A profile has a stable `prf-` ID and a name of one
or two segments. The first segment of a name with two segments is its folder.

## Decisions

1. **Two object kinds.** `profile/<namespace>/<prf-ID>` names one profile by
   its ID. `profile-folder/<namespace>/<folder>` names a folder by its name.
   Both forms have two `/`, and a collection name has none, so a form with one
   `/` stays a collection.
2. **The chain.** A profile, its folder when its name has one, its namespace
   and the installation (while the reach setting allows it). A folder, its
   namespace and the installation. The authorizer reads the folder of a
   profile by its ID at each decision, through the folder port of `WithProfiles`. A
   rename changes the folder at once, and the grant on the profile stays.
3. **Liveness.** A profile that is not live is not in its own chain: a grant
   on it, and on its folder, gives nothing for it. A grant on a folder lives
   while its namespace exists, as a grant on the namespace does.
4. **Roles.** A grant on a profile or a folder takes data actions only, as a
   grant on a namespace, a collection or a unit.
5. **Manage access.** No action `profile:manage-access` exists. The grant
   routes of a profile and a folder authorize `namespace:manage-access` on the
   profile or the folder.
6. **Lists.** A scope holds no set of profiles. A grant on a profile or a
   folder adds nothing to a list scope (fail closed). A list of profiles keeps
   `profile:read` on the namespace.
7. **Routes on one profile.** The resolver reads the profile by the name or
   the ID of the path, and returns its object. A profile that does not exist
   resolves to the namespace, so a caller with no access gets `403` whether
   the profile exists or not, and a caller with `profile:read` on the
   namespace gets `404`.
8. **Opens and sessions.** An open checks `profile:open` on the profile and
   on each profile that it imports, before it reads each revision. The read
   of an open session checks `profile:open` on the root profile of the
   session, which the server reads for the caller that owns the session.
9. **The gate key.** `profile/<namespace>/<prf-ID>`. No compatibility code: no
   tag shipped a gate on a profile.

## Structure

`identity.Object` keeps `profileID` and `profileFolder` unexported. Only
`ProfileObject`, `ProfileFolderObject` and `ParseObject` make such a value, and
each one checks the ID or the folder name. So no code can make a profile
object keyed by a name.

The folder port of the authorizer and of the reach is unexported
(`WithProfiles`), so the many literals of `ReachConfig` and
`AuthorizerConfig` do not change. What remains is a guard with a mutation
test: a reach with a grant on a profile and no port fails.

## Contract

```go
// pkg/identity
func ProfileObject(ns namespace.Name, id string) (Object, error)          // ErrInvalidObject
func ProfileFolderObject(ns namespace.Name, folder string) (Object, error) // ErrInvalidObject
func (o Object) IsProfile() bool
func (o Object) ProfileID() string
func (o Object) IsProfileFolder() bool
func (o Object) ProfileFolder() string

// pkg/access
const ObjectProfile ObjectKind = "profile"
const ObjectProfileFolder ObjectKind = "profile-folder"

// profileFolders is unexported, so the port adds no type to the SDK
// surface. A value with this one method fits WithProfiles.
type profileFolders interface {
	// The folder of the live profile, and true; false with no error when the
	// profile is not live; the store errors of the adapter otherwise.
	ProfileFolder(ctx context.Context, profile identity.Object) (string, bool, error)
}

func (a *Authorizer) WithProfiles(profiles profileFolders) *Authorizer
func (c ReachConfig) WithProfiles(profiles profileFolders) ReachConfig
// ReachOf: ErrMissingDependency for a grant on a profile with no port.
// Service.Grant: ErrNotFound for a profile that is not live; ErrInvalid for
// a role with an action outside the data family.

// pkg/gate
func ProfileScope(ns namespace.Name, id string) (Scope, error) // ErrInvalid for a name
```

API endpoints (each takes the body and answers of the other grant routes):

| Method and path | Action, on | Answers |
| --- | --- | --- |
| `GET /api/server/namespaces/{namespace}/profiles/{profileID}/grants` | `namespace:manage-access`, the profile | `200` page with `limit` and `cursor`; `400` for a name in place of the ID; `404` for a profile that is not live |
| `POST /api/server/namespaces/{namespace}/profiles/{profileID}/grants` | `namespace:manage-access`, the profile; no fresh sign-in, as for a unit | `201` grant; `400`; `403`; `404`; `409` |
| `DELETE /api/server/namespaces/{namespace}/profiles/{profileID}/grants/{id}` | `namespace:manage-access`, the profile | `204`; `404` |
| `GET`, `POST /api/server/namespaces/{namespace}/profile-folders/{folder}/grants` | `namespace:manage-access`, the folder | as above; `400` for a folder that is not a folder name |
| `DELETE /api/server/namespaces/{namespace}/profile-folders/{folder}/grants/{id}` | `namespace:manage-access`, the folder | `204`; `404` |

Stored schema: no change. A grant on a profile stores `object` and `target`
`profile/<namespace>/<prf-ID>` and `object_kind` `profile`. A grant on a folder
stores `profile-folder/<namespace>/<folder>` and `profile-folder`.

## Risks

- A grant on a profile that the reach leaves out lets a cover check approve
  too much. The reach fails with no port.
- A grant on a deleted profile gives something. The chain leaves out a profile
  that is not live.
- A name in a grant object follows a rename. The object takes only an ID.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Parse (identity) | The ID and the folder grammar; two `/` only; no hidden rune. | `TestParseProfileObjectHostile`, `TestProfileObjectConstructorsHostile` |
| Port adapter (store, wiring) | The read takes a profile object only, reads by ID only, and checks the stored name. | `TestGrantReadsProfileFolder` (both dialects), `TestStoreProfileFoldersHostile` |
| Authorizer | A profile that is not live leaves the chain; a bad folder fails; a failed read fails; no port gives no profile. | `TestProfileGrantDeletedProfile`, `TestProfileGrantHostileAuthorizer` |
| Reach | No port fails; the in-write read fails without the reads. | `TestProfileGrantReach`, `TestWriteReachProfileFolderFailsClosed` |
| Service | A grant needs a live profile and data actions only. | `TestProfileGrantService` |
| HTTP handler | The grant route takes a `prf-` ID or a folder name; each profile route resolves the object of the profile; a refusal writes a denied entry. | `TestProfileGrantRoutes`, `TestEachProfileRouteResolvesTheProfile` |
| Profile service | Each action on one profile is checked on its object at the point of use, also for each imported profile of an open. | `TestServiceChecksTheProfileObject` |
