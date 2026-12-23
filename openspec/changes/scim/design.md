## Context

SCIM is a way for an identity provider to write. It makes and disables persons, and it tells the server who is in a team. It never signs a person in, and it never gives a right by itself. This is security code: a wrong pairing disables the wrong person, and a wrong mapping gives rights.

## Decisions

1. **A connection is the unit of trust.** A connection has a server-made ID, a name, a home, one sign-in provider and one service principal. The base URL is `/scim/v2/{connectionID}`. Each SCIM object belongs to one connection, and each read and each write names the connection in its query. So no request can reach an object of another connection.
   - A provider has at most one connection that is not deleted. A unique index holds the rule.
   - The provider of a connection never changes. No route changes it, and the store has no method for it. A person who wants another provider makes a new connection.
   - A provider that comes from the start flags or the configuration file can disappear at a restart. Then the API and an alert name the missing provider. A termination still works, because a person who left must lose the access. Each other SCIM request answers 503.
   - A provider that a person disabled refuses each sign-in, and the connection works as before.
   - The kind of the provider is `oidc`, `saml` or `ldap`, because `externalId` can hold the subject of these. A change of the issuer of a provider is refused while it has a connection.
2. **The right to call is a stored grant.** The create of a connection makes, in one transaction:
   - the connection,
   - its service principal,
   - a grant of the built-in role `scim-provisioner` on the connection, with the administrator as the creator,
   - the first token,
   - the audit entry and the alert.

   The role holds `scim:read` and `scim:write`. An administrator can revoke the grant. Then each route answers 403. The connection is a new kind of grant object. The parser of object references, the access review and the reach rules know the kind. The service principal of a connection gets no other token, no other grant and no group. It is deleted only with its connection, so the routes of the principals refuse its disable and its delete. After a revoke, an administrator can give the role `scim-provisioner` on the same connection again, and no other grant.
   - The caller needs `server:manage-sign-in`, and `principal:manage-tokens` on the new service principal for the token. The check of decision 3 uses the second action, so a caller without it would make a token that stops at its first use.
   - The connection gets a right over each person that it links: it can disable the person at once. The answer to the create, its alert and the docs page say so. Before, an OpenID Connect provider could only refuse the next sign-in.
3. **A SCIM token is an access token of the kind `scim`.** The server stores its hash. Its life is at most 365 days. A connection has at most two live tokens. The token works on the routes of its connection only, and no other route accepts its kind. The IP allowlists apply to it. The end of an unused access token after its time of inactivity applies too.
   - A SCIM token ends when its maker loses the last act-as path, as each service token does. The check at each use covers the kind `scim`.
   - So a termination of the maker completes first, and then ends the token. The server raises an alert that says that the sync stopped and how to make a new token.
   - A second administrator can make the second token before the first person leaves. The connection names the maker of each token, and shows when all live tokens have one maker.
4. **The pairing.** The administrator names a sign-in provider that exists. The `externalId` of a user is the subject of the person at that provider, so the subject of the principal is `<provider ID>:<externalId>`. The server compares it byte for byte. It never compares `userName` or an email. An `externalId` that makes a subject of more than 255 bytes answers 400, as a sign-in refuses it.
   - Microsoft Entra ID is not supported yet. The server takes the subject of an OIDC sign-in from the claim `sub`. Entra ID makes another `sub` for each application, so SCIM cannot send it. A termination would then disable no one who signs in. The docs page says this. The create of a connection answers 400 for a provider whose issuer is a known issuer of Entra ID.
   - For Okta, this text assumes that `externalId` can be the claim `sub`. No one has verified it. The docs page says "not verified", and gives the check of decision 5 until a test with a real Okta account passes.
5. **A check of the pairing before the switch-on.** The connection shows three numbers: the SCIM users, the ones whose principal signed in through the provider, and the ones that never signed in. The docs page tells the administrator to provision one person who already signs in, and to see that person in the second number, before they provision more. A principal counts as signed in when its subject has the ID of the provider and the time of its last sign-in is set. This reads the principal only, so it does not need a stored session. The numbers inform a person. No rule reads them.
6. **Users.** A create with an `externalId` that no principal has makes a person with the source `scim`, no grant and no group. The server keeps the SCIM attributes in a row of the connection, and not in the principal. `externalId` never changes after the create (`mutability`). RFC 7643 lets a client change it. This server does not, because it is the key. `externalId` and `userName` are unique in a connection. `externalId` is compared exactly, and `userName` without regard to case, as RFC 7643 says.
   - A create with no `externalId` answers 400 `invalidValue`. A create with no `active` counts as `active: true`.
   - A create with `active: false` makes a disabled person. When the principal exists, it is a termination with each guard of decision 10.
   - A create with `active: true` for a person that the same connection disabled is an enable of decision 11.
   - A `PUT` with no `active` keeps the stored value. A `remove` of `active` answers 400, so no request enables a person by an omission.
   - A create for a person that another source disabled answers 201 with `active: false`. It enables no one.
   - Each write finds the principal by its subject in the transaction, not by a stored ID alone. When an administrator deleted the principal, the SCIM user has none. A later `active: true` makes a new person with no grant. When a principal with another ID has the subject now, the rules of decision 7 run again for it.
   - When no principal has the subject of a sign-in and an inactive or deleted SCIM user of a live connection has it, the server refuses the sign-in. So a delete of the principal does not undo a termination. When a principal exists, only its disable rows decide. So an administrator who enables the person, or makes the principal again, brings the person back.
7. **Links to a principal that exists.** A link gives the connection the right to disable the person and to put the person in mapped groups. The server decides in the transaction of the create, from the reach of the principal.
   - **A person with no protected rights.** The link applies at once. The site administrator who made the connection gave this right.
   - **A person with protected rights.** The person is in a protected group, or the reach of the principal holds a sensitive action that is not confined to one namespace. A direct grant counts, and so does an act-as path. The function is the one that decides whether a group is protected. A reach that the server cannot read counts as protected.
   - The server refuses the create for a person with protected rights: 403 `scim.protected-person`, with a denied audit entry. There is no SCIM user and no link, so the provider has no user to deactivate. A stolen SCIM token cannot disable an administrator in this way.
   - The provider may still believe that it manages this person. So the connection lists each refused person in `refusedUsers`, with the subject, the name and the time. One critical notification for each subject says that a person must disable this account by hand when the person leaves. A repeated create changes the time only. The list ends when the create works, or when an administrator removes the entry.
   - A way to link such a person with an approval is the change `scim-links-to-protected-members`. It waits for a decision of the owner about ADR 70 decisions 19 and 22. This change builds no part of it.
   - A person who has a link and gets protected rights later keeps the link, and a termination applies at once. The connection lists these persons in `protectedUsers`, which the server computes at each read. The docs page says that the token of the connection can disable them.
8. **Who SCIM cannot write.** The service refuses a principal that is not a person, a break-glass account, a temporary administrator, a dev person, a local user, and each reserved subject. The refusal is 403 with an audit entry. SCIM cannot change `userName` or `emails` of a person with protected rights, by the test of decision 7. When a request holds such a change and also `active: false`, the termination applies and the audit entry names the change that did not happen.
9. **The disable record.** Main keeps one time for a disabled principal, with no source. This change adds the table `principal_disables`: the principal, the source kind, the source ID, the actor and the time. A principal has at most one row for each source. `disabled_at_ms` of the principal is the earliest time of the rows, and only the operations on the rows write it. A time with no row counts as a row of an administrator, so SCIM cannot enable the person.
   - Each code path that disables a principal writes its row: an administrator, the disable of a break-glass account with its notice, the inactivity of tokens, a directory that reports a disabled person at a sign-in, the end of a temporary administrator, the replays of a restore, and SCIM.
   - An administrator can disable a person that SCIM already disabled. This adds a row, so SCIM cannot enable the person.
   - An enable by an administrator or by SCIM sets the time of the last activity of the principal, so the rule for inactive persons does not disable the person again at once.
   - An enable by an administrator removes all rows. The SCIM user keeps `active: false` until the provider sends another value. A later termination from the provider disables the person again.
10. **A termination.** `active: false` and `DELETE` do the same in one transaction: they add the disable row of the connection, set the SCIM user inactive, add 1 to the session generation, end the memberships of the connection, and write the audit entry. The access tokens stay and do not work, because the person is disabled. With `identity.revokeTokensOnRemoval` on, the transaction revokes them too. The setting applies also to a person that a directory reports as disabled at a sign-in. After a `DELETE`, the row stays for the history, and a `GET` answers 404. A new create with the same `externalId` starts a new SCIM user for the same principal.
    - It needs its own store method. The disable of the API refuses each break-glass account with another error, needs the reach of the caller, and does not add to the session generation.
    - **A lasting administrator stays.** After each SCIM change that ends a person or a membership, at least one lasting site administrator must remain. The check runs in the transaction, under the lock of the other checks of administrators. A lasting site administrator is enabled, is not a temporary administrator, and has a grant or a membership with no end. The person can also sign in: a break-glass account that works by the query of the break-glass guard, a local user, or a person whose sign-in provider exists and is enabled. The count of main is not enough: it counts a break-glass account with no passkey and a temporary administrator.
    - A termination that would break this rule answers 409 `scim.last-site-administrator`. The person keeps the access. In the same transaction, the server stores the termination as not applied, and writes a denied audit entry and one critical notification. The connection shows it in `unappliedTerminations` until a person applies it or the provider sends `active: true`. A person applies it with one request after another administrator exists.
    - With a break-glass account that works, a mass termination can disable each other site administrator. That is the intent: each termination is real, a break-glass account is the way back, and the removal alert fires. The docs page says so.
    - SCIM writes to no break-glass account, so no SCIM request changes the number of working break-glass accounts. The operation of decision 12 and each delete of a mapping also skip a break-glass account, with an audit entry, and check that two working accounts remain in the same transaction. This is a second layer.
    - A termination works in maintenance mode, because it only reduces access. It does all its steps, and it writes the journal entry of the NEW kind `scim-termination` with the principal and the connection. The journal gets a column for the connection. After a restore, the replay does the same steps again. When the restored data has no such connection or SCIM user, the replay still writes the disable row. The replay does each check again: the persons of decision 8 and the lasting administrator. It skips an entry that a check refuses, with an audit entry and an alert.
    - The revoke of a SCIM token and the delete of a connection work in maintenance mode too, each with its journal entry. A `PATCH` can enable or disable, so the store decides it by its content and not by its route.
11. **An enable.** `active: true` removes the disable row of the connection. When another row exists, the server answers 403, changes nothing and writes an audit entry. The row of the connection stays too, so the answer is the same after each repeat. In the same transaction, the server applies the SCIM groups of the person again from the stored lists. A membership that is suspended in a protected group stays suspended. A group whose mapping is blocked is skipped, with an audit entry and an alert, and the enable works.
12. **Groups.** A SCIM group is a list of the identity provider: an ID of the server, `displayName`, `externalId` and members. It is not a group of the glossary, and no grant can name it. The administrator maps the ID of a SCIM group to a group with `PutGroupMapping` (source `scim`, source ID = the connection). After each change of members, the service gives the applier the full set of SCIM group IDs of each changed person. The applier decides about trust, full sync, suspension and pins. It also checks that the reach of the member covers the delegation of the group. It is the same code as for a sign-in, and it takes at most 1000 values for one person. A request that puts a person in more SCIM groups answers 413.
    - The list of the provider and the memberships are two things. The server always stores the member in the SCIM group. When the person is disabled, the applier does not run for this person, and an audit entry says so. The enable applies the stored list. So one disabled person never makes a group request fail.
    - Main opens a transaction in the applier, does nothing without a mapping, and refuses a disabled person. This change gives it the transaction of the caller, and a second operation "end each membership of this source" that needs no mapping and accepts a disabled person.
13. **Protected groups.** The identity provider cannot add a member to a protected group that does not trust it.
    - The write of a mapping to such a group answers 409. The error names the trust setting of the group.
    - The write of a mapping also needs a caller whose reach covers the whole reach of the group. A mapping adds members, so without this rule a caller with `server:manage-sign-in` could fill a group that has more rights than the caller. The store runs the check in its transaction. Else the answer is 403 `scim.reach-too-small`, with a denied audit entry.
    - A person who gives a mapped group a new grant needs the right to give that grant. This is the rule of each grant, and the mapping changes nothing.
    - When a mapped group becomes protected or loses its trust later, the mapping is blocked. The API shows the state, and an alert names the group and the mapping. The server computes the state at each read and at each add from the reach of the group, so no stored state can be wrong. A transaction that changes a grant, a role or a trust compares the state before and after, and writes the alert.
    - A grant that makes a group protected while SCIM members are in it needs a decision about the trust in the same request. The open change `refuse-protecting-grant-without-trust-decision` builds this rule for each member of an identity provider, and this change depends on it.
    - A request that adds a member to a SCIM group with a blocked mapping gets a SCIM error (403), and changes nothing. When the request also had removals, the alert names each removal that did not happen.
    - A request that only removes members always works. A `PUT` of a group counts as the difference to the stored members.
    - A termination is a request for a user, and no blocked mapping stops it.
14. **Changes of a mapping.** A new mapping applies to the members that exist. The delete of a mapping removes the memberships that only it gave, also for the last mapping. It keeps a lasting administrator, as decision 10 says, and else answers 409 and changes nothing. For a protected group, it needs the same reach as the write. Up to 1000 members, this is in the transaction of the change. For more, a durable operation applies batches of 100 persons, and the mapping shows `applying` with the count of persons left. A SCIM group has at most 10,000 members.
15. **An atomic `PATCH`.** The service computes the result of all operations in memory from the stored row, checks it, and writes it in one transaction. One refused operation ends the request with no change.
16. **What the clients send.** The operation names have any case. `active` can be a boolean or one of the strings `"True"`, `"False"`, `"true"` and `"false"`. A `PUT` holds the whole user, except `active`.
    - The server ignores each attribute of the core and enterprise schemas of RFC 7643 that it does not keep, for example `password`, `locale`, `groups` and `title`. It never stores, logs or audits their values, and no answer shows them. Okta documents a create that always holds `password`, so a refusal would stop each create. RFC 21 proposed a refusal.
    - An attribute of no known schema answers 400 `invalidValue`, and the error names it.
    - A member can hold `value`, `display`, `type` and `$ref`. The server reads `value` only.
    - A `PATCH` operation can have no path and an object as its value. The path can be an attribute that the server keeps, a sub-attribute of `name`, `emails[type eq "work"].value` or `members[value eq "<id>"]`.
    - A `remove` of `members` with an array as its value removes only those members. A `remove` of `members` with no array and no filter removes all of them.
    - A read-only attribute in a `PUT` or a create is ignored. A `PATCH` value of a group can hold the `id` of the same group, as Okta sends it for a new name. Another `id` answers 400 `mutability`.
    - The content type is `application/scim+json` or `application/json`. A `PATCH` of a user answers 200 with the user. A `remove` with a filter that finds nothing answers 204 for a group and changes nothing.
    - `excludedAttributes=members` works on the group routes. A `PATCH` of a group answers 204.
17. **Filters.** `eq` on `userName`, `externalId` and `displayName`, joined with `and`. `displayName` and `userName` compare without regard to case. Another filter answers 400 `invalidFilter`. The parser gives a struct with one optional value for each attribute, so no filter text reaches SQL.
18. **Limits.** A body of at most 1 MiB, 1000 members in one request, 100 results in one page, 100,000 users and 10,000 groups in one connection. A request over a limit answers 413 or 429 and changes nothing. A connection has 25 requests each second with a burst of 100, and the answer 429 has `Retry-After`. It bounds the load of one connection. It is not a limit on terminations: a provider that sends the request again gets it applied.
19. **Alerts.** Each change of a connection or a token writes an audit entry, and a notification to the outbox, in the transaction of the change. A failed write ends the change. The scan of the token expiry warns 14 days and 3 days before the expiry. It uses the settings and the marker of the warnings of access tokens, so a restart sends no second warning. Main leaves out a service principal of the installation in this scan, so the kind `scim` has its own branch. The warning goes to the site administrators.
20. **Removals count.** Each membership that a SCIM request ends counts one, for the connection and for its group. A termination that ends no membership counts one for the connection. So a termination of a person in one mapped group counts one, and not two. The removal log gets a record with no group for this case. This record counts for the limit of 10 members only, and never for the limit of 20 percent, which needs the size of a group. The notification then has a text with no group. A repeated termination of a person who is already ended counts nothing. The limits are those of the removal alert. The alert never stops a removal. The source kind `scim-token` gets the name `scim-connection`, because its ID is the ID of a connection.
21. **Errors.** An error has the form of RFC 7644 section 3.12. It also has the members `errorCode` and `errorArgs` with the code and the arguments of the catalog. A SCIM client ignores members that it does not know.
22. **A restore.** `principal_disables` and each table of this change belong to the access tables of a backup. So a restore that keeps the access tables keeps each termination. A restore that replaces them brings back a person that SCIM disabled after the backup, and maybe a token that a person revoked. The provider may never send that termination again. So the transaction that swaps the tables does these steps:
    - It reads the live rows of `principal_disables` with the source `scim` before the swap, and writes them again for each principal that the backup has. When it cannot read them, the restore continues, and the audit entry says so.
    - It revokes each SCIM token.
    - It sets each connection to `suspended`, and each SCIM route answers 503 or 401. An alert asks a person to act.
    - The administrator looks at the mappings and the grant, which the answer lists, makes a new token and resumes the connection. Its state is then `reconciling`: it accepts requests, and it lists each active user that no request has named since the restore.
    - The administrator starts a full provisioning at the provider. A user that a request names leaves the list. For each user that stays in the list, the administrator chooses to end the person or to keep the person. The connection is `active` when the list is empty.
    - A connection that a person made after the backup is gone. The administrator makes it again. The docs page says so.

## Structure

- `scim.Filter`, `scim.UserPatch` and `scim.GroupPatch` have unexported fields and one constructor each. The store takes only these types, so no raw text of a request reaches it.
- The store methods take a `scim.ConnectionID`. No method reads or writes a user or a group by its ID alone.
- A SCIM group has its own table and its own ID type. A grant and a mapping target name a group of `pkg/principal`, so a SCIM group cannot get a grant.
- The service has no method that sets a principal enabled. It removes the disable row of its connection, and the state of the principal follows from the rows.
- The provider of a connection is a field with no setter, in the type and in the store.

Packages: the port and the types in `pkg/scim`, its suite in `pkg/scim/scimtest`, the service in `internal/scimsvc`, the wire format and the routes in `internal/api/scim`, and the adapters in `internal/store/sqlite` and `internal/store/postgres`.

A write of the installation home has no namespace fence, as the other writes of installation principals. The connection ID in the statement takes its place.

## Contract

Management routes. Each needs `server:manage-sign-in`, and each change needs a fresh step when `freshAuthEnabled` is on.

| Method and path | Answer |
| --- | --- |
| `POST /api/server/scim-connections` | 201 with the connection, the base URL and the token. The token shows once |
| `GET /api/server/scim-connections` and `/{id}` | 200 with the state, the provider, the principal, the grant, the numbers of decision 5, `refusedUsers`, `protectedUsers`, `unappliedTerminations`, and each token with its maker, expiry and last use, never its value |
| `PATCH /api/server/scim-connections/{id}` | 200. Changes the name, or resumes a suspended connection. 409 when its provider is missing |
| `DELETE /api/server/scim-connections/{id}` | 200 with `endedMemberships`. Revokes the tokens and ends the memberships of the connection. Disables no person. 409 when `unappliedTerminations` is not empty, or when no lasting administrator would remain |
| `POST /api/server/scim-connections/{id}/tokens` | 201 with the token. 409 when two live tokens exist |
| `DELETE /api/server/scim-connections/{id}/tokens/{tokenID}` | 204 |
| `POST /api/server/scim-connections/{id}/users/{userID}/termination` | 204. Applies a termination of `unappliedTerminations`. 404 when there is none, 409 when no lasting administrator would remain |
| `DELETE /api/server/scim-connections/{id}/refused-users/{refusedID}` | 204. Removes the entry of the list. Gives no link |
| `GET /api/server/scim-connections/{id}/unconfirmed-users` | 200 with the users of the state `reconciling` |
| `POST /api/server/scim-connections/{id}/unconfirmed-users/{userID}` | 204. The body is `{"action":"keep"}` or `{"action":"end"}`. The reach of the caller covers the person for `end` |
| `GET /api/server/scim-connections/{id}/groups` | 200 with the SCIM groups, their IDs and their mappings, each with the state `applied`, `applying` or `blocked` |
| `PUT` and `DELETE /api/server/scim-connections/{id}/groups/{scimGroupID}/mappings/{groupID}` | 204 |

SCIM routes. Each needs `scim:read` or `scim:write` on the connection.

| Path under `/scim/v2/{connectionID}` | Methods |
| --- | --- |
| `/ServiceProviderConfig`, `/ResourceTypes`, `/Schemas` | `GET` |
| `/Users`, `/Groups` | `GET`, `POST` |
| `/Users/{id}`, `/Groups/{id}` | `GET`, `PUT`, `PATCH`, `DELETE` |

A sign-in provider that a connection names cannot be deleted: the delete answers 409 and names the connection.

The port of `pkg/scim`. Each write takes its audit entry and commits with it.

```go
// ConnectionStore keeps the connections.
CreateConnection(ctx context.Context, c NewConnection, e audit.Entry) (Connection, error)
GetConnection(ctx context.Context, id ConnectionID) (Connection, error)
ListConnections(ctx context.Context) ([]Connection, error)
RenameConnection(ctx context.Context, id ConnectionID, name string, e audit.Entry) error
SetConnectionState(ctx context.Context, id ConnectionID, s ConnectionState, e audit.Entry) error
DeleteConnection(ctx context.Context, id ConnectionID, e audit.Entry) error

// UserStore keeps the users of one connection.
CreateUser(ctx context.Context, id ConnectionID, u NewUser, check PersonCheck, e audit.Entry) (User, error)
GetUser(ctx context.Context, id ConnectionID, user UserID) (User, error)
ListUsers(ctx context.Context, id ConnectionID, f Filter, p Page) ([]User, int64, error)
UpdateUser(ctx context.Context, id ConnectionID, user UserID, p UserPatch, check PersonCheck, e audit.Entry) (User, error)
TerminateUser(ctx context.Context, id ConnectionID, user UserID, t Termination, e audit.Entry) (Terminated, error)
EnableUser(ctx context.Context, id ConnectionID, user UserID, e audit.Entry) (User, error)
StoreRefusedUser(ctx context.Context, id ConnectionID, r RefusedUser, e audit.Entry, n notify.Notification) error
ListRefusedUsers(ctx context.Context, id ConnectionID) ([]RefusedUser, error)
DeleteRefusedUser(ctx context.Context, id ConnectionID, refused RefusedID, e audit.Entry) error
StoreUnappliedTermination(ctx context.Context, id ConnectionID, user UserID, e audit.Entry, n notify.Notification) error
ListUnconfirmedUsers(ctx context.Context, id ConnectionID) ([]User, error)
KeepUser(ctx context.Context, id ConnectionID, user UserID, e audit.Entry) error
CountPairing(ctx context.Context, id ConnectionID) (Pairing, error)

// GroupStore keeps the groups of one connection.
CreateGroup(ctx context.Context, id ConnectionID, g NewGroup, e audit.Entry) (Group, error)
GetGroup(ctx context.Context, id ConnectionID, group GroupID, members bool) (Group, error)
ListGroups(ctx context.Context, id ConnectionID, f Filter, p Page) ([]Group, int64, error)
UpdateGroup(ctx context.Context, id ConnectionID, group GroupID, p GroupPatch, e audit.Entry) (GroupChange, error)
DeleteGroup(ctx context.Context, id ConnectionID, group GroupID, e audit.Entry) (GroupChange, error)
PutMapping(ctx context.Context, id ConnectionID, group GroupID, target string, check MappingCheck, e audit.Entry) (MappingState, error)
DeleteMapping(ctx context.Context, id ConnectionID, group GroupID, target string, check MappingCheck, e audit.Entry) error
ListMappings(ctx context.Context, id ConnectionID) ([]Mapping, error)
```

`PersonCheck` and `MappingCheck` are functions that the store calls in its transaction, with the reach that it read there. The service gives the functions. So a right that the person or the group gets during the request cannot pass unchecked. A method refuses a nil function. `Termination` holds the IDs of the enabled sign-in providers, for the check of the lasting administrator, because a provider of a start flag has no row. The mappings are the group mappings of `pkg/principal` with the source `scim`. A durable operation holds the progress of `applying`.

Sentinels of `pkg/scim`: `ErrInvalid`, `ErrNotFound`, `ErrUniqueness`, `ErrMutability`, `ErrSuspended`, `ErrPersonRefused`, `ErrDisabledElsewhere`, `ErrProtectedPerson`, `ErrReachTooSmall`, `ErrMappingBlocked`, `ErrLimit`. The last site administrator gives `access.ErrLastSiteAdministrator`.

| NEW error code | Status | When |
| --- | --- | --- |
| `scim.unauthenticated` | 401 | No live token of the connection |
| `scim.connection-suspended` | 503 | The provider is missing, or a restore suspended the connection |
| `scim.provider-unsupported` | 400 | The subject of the provider cannot be an `externalId` |
| `scim.provider-in-use` | 409 | The provider has a connection |
| `scim.token-limit` | 409 | Two live tokens exist |
| `scim.not-found` | 404 | No such connection, token, user, group or mapping, or it belongs to another connection |
| `scim.principal-reserved` | 409 | A token, a grant or a group for the service principal of a connection |
| `scim.reach-too-small` | 403 | The reach of the caller does not cover the group of a mapping, or the person that the caller ends |
| `scim.uniqueness` | 409 | The `externalId` or the `userName` exists |
| `scim.mutability` | 400 | A change of `externalId` |
| `scim.invalid-filter`, `scim.invalid-path`, `scim.invalid-value` | 400 | The input is not accepted |
| `scim.person-refused` | 403 | A person of decision 8 |
| `scim.disabled-elsewhere` | 403 | An enable, and another source disabled the person |
| `scim.protected-person` | 403 | A create for a person with protected rights, or a change of `userName` or `emails` of one |
| `scim.mapping-blocked` | 403 | An add to a SCIM group with a blocked mapping |
| `scim.mapping-protected` | 409 | A mapping to a protected group without trust |
| `scim.last-site-administrator` | 409 | No lasting site administrator would remain |
| `scim.too-large`, `scim.rate-limited` | 413, 429 | A limit of decision 18 |

Tables, in the baseline of each dialect:

| Table | Columns | Unique |
| --- | --- | --- |
| `scim_connections` | ID, name, home, provider ID, principal ID, state, creator, times | The provider ID, among the rows that are not deleted |
| `scim_users` | connection ID, ID, `external_id`, `user_name`, `user_name_key`, the kept attributes, principal ID, time of a termination that did not apply, confirmed after a restore, active, times | `external_id` and `user_name_key` in a connection, among the rows that are not deleted |
| `scim_groups` | connection ID, ID, `external_id`, `display_name`, times | The ID in a connection |
| `scim_group_members` | connection ID, group ID, user ID | All three |
| `scim_refused_users` | connection ID, ID, `external_id`, `user_name`, first and last time. At most 1000 rows for a connection; then the oldest row goes, with an audit entry | `external_id` in a connection |
| `principal_disables` | principal ID, source kind, source ID, actor, time | The principal, the source kind and the source ID |

Each ID is a text, each time is a number of milliseconds, and each state has a CHECK. `emails` and `name` are one JSON text each. The server sends no `ETag` and says so in `/ServiceProviderConfig`.

A user has the attributes `id`, `externalId`, `userName`, `displayName`, `name`, `emails`, `active` and `meta`. A group has `id`, `externalId`, `displayName`, `members` and `meta`. The pages use `startIndex` and `count`, as RFC 7644 section 3.4.2.4 says.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler | The kind of the token, the connection of the token, the size limit, the strict decode, the content type | No token, a personal token of a site administrator, a SCIM token of another connection, an expired token, a body of 1 MiB and 1 byte, a repeated JSON key, an attribute of no known schema |
| Constructors of `pkg/scim` | The allowlist of attributes, operations and filter terms, the text checks | A filter with a quote, a line feed, `or`, `co` or a nested term; a `PATCH` path of another attribute; a hidden character in each text |
| Service | The grant at the point of use, the persons of decision 8, the protected rights of decision 7, the reach of the caller of a mapping, the blocked mappings of decision 13 | A revoked grant; an `externalId` of a break-glass account, a dev person, a local user and a housekeeping subject; `active: true` for a person that an administrator disabled; a create for a person with a direct grant of `site-administrator`; a mapping by a caller with less reach than the group; an add to a group with a blocked mapping |
| Store adapter | The connection ID in each statement, the unique indexes, the disable rows, the checks of the last site administrator and of break-glass in the transaction | The ID of a user of another connection; two creates at once; an enable with another connection; a disable of a break-glass account; a termination that leaves only a temporary administrator, or only a break-glass account with no passkey; a nil check function; a second connection for one provider |
| Applier of the group values | Protected and closed groups, the reach of the member, pins, the home of a group | The conformance suite of the applier with the source `scim` |

## Threat model

| STRIDE | Threat | Guard |
| --- | --- | --- |
| Spoofing | A stolen SCIM token adds its thief to a team | It cannot sign in. It can fill a mapped group that is not protected with an existing person, so the docs page says which groups to map. The allowlist narrows where the token works |
| Tampering | A person changes their user name at the provider to the name of an administrator | The pairing never reads `userName` |
| Repudiation | A change with no record | The audit entry is in the transaction of the change |
| Information disclosure | A token reads the persons of the installation | A list shows the users of the connection only. A create for a person that another source disabled answers `active: false`, which tells the provider that the person exists. The provider sent the subject, so it knows the person |
| Tampering | A create links the principal of an administrator, so that a stolen token can disable it | The server refuses a link to a person with protected rights |
| Elevation of privilege | A person with `server:manage-sign-in` only maps a SCIM group to a group with more rights | The mapping needs a caller whose reach covers the group, checked in the transaction |
| Denial of service | A token disables each person | Break-glass accounts and temporary administrators are out of reach, and a lasting site administrator who can sign in stays. The removal alert shows the count. The audit log names each person, and an administrator can enable them again |
| Elevation of privilege | A provider maps itself to an administrator group | Only a person with `server:manage-sign-in` writes a mapping, and a mapping to a protected group needs the trust of the group |

## Failure modes

| Step | Failure | State after |
| --- | --- | --- |
| Create a user | Two creates at once | One row. The other request answers 409 |
| `PATCH` | One operation is refused | No change |
| Termination | The audit write fails | 500 and no change. The provider sends the request again |
| Termination | Maintenance mode is on | The termination does all its steps and is in the journal. Other writes answer 503 |
| Create for a person with protected rights | A person leaves and the provider has no user | The person keeps the access. The refused create sent a critical notification, and the connection lists the person |
| Termination | No lasting administrator would remain | 409. The termination is stored as not applied, a critical notification goes out, and the person keeps the access |
| Termination | The person made the only live token | The termination completes. Then the token ends, and an alert says that the sync stopped |
| Termination and sign-in at once | The sign-in read the person before the termination | The start of the session checks the disabled state in the store, and is refused |
| Removal alert | The write of the alert fails after the commit | The removal stays. The next removal tries the alert again |
| Restore that replaces the access tables | A person that SCIM disabled after the backup is enabled | The person is disabled again from the live row. When the live rows cannot be read, the list of the state `reconciling` shows the person |
| Mapping of a large group | The server stops | The durable operation continues. The mapping shows `applying` |

## Risks

- A provider that sends another value as `externalId` than its sign-in subject makes a second principal for each person. A termination then disables the wrong record, and the real person keeps the access. The numbers of decision 5 show it, and the docs page asks for the check before the switch-on.
- The recorded requests of the providers can change. The e2e fixtures name the date of the record.
