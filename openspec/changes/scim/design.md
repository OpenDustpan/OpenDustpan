## Context

SCIM is a way for an identity provider to write. It makes and disables persons, and it tells the server who is in a team. It never signs a person in, and it never gives a right by itself. This is security code: a wrong pairing disables the wrong person, and a wrong mapping gives rights.

## Decisions

1. **A connection is the unit of trust.** A connection has a server-made ID, a name, a home, one sign-in provider and one service principal. The base URL is `/scim/v2/{connectionID}`. Each SCIM object belongs to one connection, and each read and each write names the connection in its query. So no request can reach an object of another connection.
   - A provider has at most one connection that is not deleted. A unique index holds the rule.
   - The provider of a connection never changes. No route changes it, and the store has no method for it. A person who wants another provider makes a new connection.
   - A provider that comes from the start flags or the configuration file can disappear at a restart. Then the connection is suspended: each SCIM route answers 503, and the API and an alert name the missing provider.
2. **The right to call is a stored grant.** The create of a connection makes, in one transaction:
   - the connection,
   - its service principal,
   - a grant of the built-in role `scim-provisioner` on the connection, with the administrator as the creator,
   - the first token,
   - the audit entry and the alert.

   The role holds `scim:read` and `scim:write`. An administrator can revoke the grant. Then each route answers 403. The connection is a new kind of grant object. The parser of object references, the access review and the reach rules know the kind. The service principal of a connection gets no other token, no other grant and no group. It is deleted only with its connection.
3. **A SCIM token is an access token of the kind `scim`.** The server stores its hash. Its life is at most 365 days. A connection has at most two live tokens. The token works on the routes of its connection only, and no other route accepts its kind. The IP allowlists apply to it.
   - A SCIM token ends when its maker loses the last act-as path, as each service token does. The check at each use covers the kind `scim`.
   - So a termination of the maker completes first, and then ends the token. The server raises an alert that says that the sync stopped and how to make a new token.
   - A second administrator can make the second token before the first person leaves. The connection names the maker of each token, and shows when all live tokens have one maker.
4. **The pairing.** The administrator names a sign-in provider that exists. The `externalId` of a user is the subject of the person at that provider, so the subject of the principal is `<provider ID>:<externalId>`. The server compares it byte for byte. It never compares `userName` or an email. An `externalId` that makes a subject of more than 255 bytes answers 400, as a sign-in refuses it.
   - Microsoft Entra ID is not supported yet. The server takes the subject of an OIDC sign-in from the claim `sub`. Entra ID makes another `sub` for each application, so SCIM cannot send it. A termination would then disable no one who signs in. The docs page says this. The create of a connection answers 400 for a provider whose issuer is a known issuer of Entra ID.
   - For Okta, this text assumes that `externalId` can be the claim `sub`. No one has verified it. The docs page says "not verified", and gives the check of decision 5 until a test with a real Okta account passes.
5. **A check of the pairing before the switch-on.** The connection shows three numbers: the SCIM users, the ones whose principal signed in through the provider, and the ones that never signed in. The docs page tells the administrator to provision one person who already signs in, and to see that person in the second number, before they provision more.
6. **Users.** A create with an `externalId` that no principal has makes a person with the source `scim`, no grant and no group. The server keeps the SCIM attributes in a row of the connection, and not in the principal. `externalId` never changes after the create (`mutability`). RFC 7643 lets a client change it. This server does not, because it is the key. `externalId` and `userName` are unique in a connection. `externalId` is compared exactly, and `userName` without regard to case, as RFC 7643 says.
   - A create with `active: false` makes a disabled person.
   - A create for a person that another source disabled answers 201 with `active: false`. It enables no one.
   - Each write finds the principal by its subject in the transaction, not by a stored ID alone. When an administrator deleted the principal, the SCIM user has none. A later `active: true` makes a new person with no grant.
   - A sign-in whose subject has an inactive SCIM user is refused, also when no principal exists. So a delete of the principal does not undo a termination.
7. **Links to a principal that exists.** Two cases:
   - **The identity is already recorded.** The principal signed in through the provider of the connection, and its subject is exactly `<provider ID>:<externalId>`. The SCIM user is linked at once, also for a member of a protected group. The link gives nobody a new way to sign in, and it changes no grant and no group. A termination works at once.
   - **Each other principal with that subject**, for example one that an administrator made by hand and that never signed in. For an ordinary person, the link applies at once. For a member of a protected group, the link waits. The create answers 201, and the connection lists the pending link. A person whose reach covers each protected group of the member confirms or refuses it. Until then, no SCIM write reaches the principal, and a termination raises an alert that names the person.
   - The audit entry of each link names the case.
8. **Who SCIM cannot write.** The service refuses a principal that is not a person, a break-glass account, a temporary administrator, a dev person, a local user, and each reserved subject. The refusal is 403 with an audit entry. SCIM cannot change `userName` or `emails` of a member of a protected group.
9. **The disable record.** Main keeps one time for a disabled principal, with no source. This change adds the table `principal_disables`: the principal, the source kind, the source ID, the actor and the time. A principal has at most one row for each source. A person is disabled while a row exists. Each code path that disables a principal writes its row: an administrator, the inactivity of tokens, a directory that reports a disabled person at a sign-in, the end of a temporary administrator, and SCIM.
   - An administrator can disable a person that SCIM already disabled. This adds a row, so SCIM cannot enable the person.
   - An enable by an administrator removes all rows.
10. **A termination.** `active: false` and `DELETE` do the same in one transaction: they add the disable row of the connection, add 1 to the session generation, end the memberships of the connection, and write the audit entry. The access tokens stay and do not work, because the person is disabled. With `identity.revokeTokensOnRemoval` on, the transaction revokes them too. The setting applies also to a person that a directory reports as disabled at a sign-in. After a `DELETE`, the row stays for the history, and a `GET` answers 404. A new create with the same `externalId` starts a new SCIM user for the same principal.
    - It needs its own store method. The disable of the API refuses each break-glass account with another error, needs the reach of the caller, and does not add to the session generation.
    - A termination of the last enabled site administrator answers 409 with an alert and an audit entry. Nothing changes. SCIM writes to no break-glass account, so terminations of all other persons leave each break-glass path as it is.
    - In maintenance mode, a termination only adds the disable row and writes the journal entry with the ID of the connection. The end of the memberships runs after the maintenance mode, from the row.
11. **An enable.** `active: true` removes the disable row of the connection. When another row exists, the server answers 403, changes nothing and writes an audit entry. In the same transaction, the server applies the SCIM groups of the person again, because the provider sends changes and not the full state. A membership that is suspended in a protected group stays suspended until a person restores it.
12. **Groups.** A SCIM group is a list of the identity provider: an ID of the server, `displayName`, `externalId` and members. It is not a group of the glossary, and no grant can name it. The administrator maps the ID of a SCIM group to a group with `PutGroupMapping` (source `scim`, source ID = the connection). After each change of members, the service gives the applier the full set of SCIM group IDs of each changed person. The applier decides about trust, full sync, suspension and pins. It also checks that the reach of the member covers the delegation of the group. It is the same code as for a sign-in, and it takes at most 1000 values for one person.
    - Main opens a transaction in the applier, does nothing without a mapping, and refuses a disabled person. This change gives it the transaction of the caller, and a second operation "end each membership of this source" that needs no mapping and accepts a disabled person.
13. **Protected groups.** The identity provider cannot add a member to a protected group that does not trust it.
    - The write of a mapping to such a group answers 409. The error names the trust setting of the group.
    - When a mapped group becomes protected or loses its trust later, the mapping is blocked. The API shows the state, and an alert names the group and the mapping.
    - A request that adds a member to a SCIM group with a blocked mapping gets a SCIM error (403), and changes nothing. When the request also had removals, the alert names each removal that did not happen.
    - A request that only removes members always works. A `PUT` of a group counts as the difference to the stored members.
    - A termination is a request for a user, and no blocked mapping stops it.
14. **Changes of a mapping.** A new mapping applies to the members that exist. The delete of a mapping removes the memberships that only it gave, also for the last mapping. Up to 1000 members, this is in the transaction of the change. For more, a durable operation applies batches of 100 persons, and the mapping shows `applying` with the count of persons left. A SCIM group has at most 10,000 members.
15. **An atomic `PATCH`.** The service computes the result of all operations in memory from the stored row, checks it, and writes it in one transaction. One refused operation ends the request with no change.
16. **What the clients send.** The operation names have any case. `active` can be a boolean or one of the strings `"True"`, `"False"`, `"true"` and `"false"`. A `PUT` holds the whole user.
    - The server ignores each attribute of the core and enterprise schemas of RFC 7643 that it does not keep, for example `password`, `locale`, `groups` and `title`. It never stores, logs or audits their values, and no answer shows them. Okta documents a create that always holds `password`, so a refusal would stop each create. RFC 21 proposed a refusal.
    - An attribute of no known schema answers 400 `invalidValue`, and the error names it.
    - A member can hold `value`, `display`, `type` and `$ref`. The server reads `value` only.
    - A `PATCH` operation can have no path and an object as its value. The path can be an attribute that the server keeps, a sub-attribute of `name`, `emails[type eq "work"].value` or `members[value eq "<id>"]`.
    - A `remove` of `members` with an array as its value removes only those members. A `remove` of `members` with no array and no filter removes all of them.
    - `excludedAttributes=members` works on the group routes. A `PATCH` of a group answers 204.
17. **Filters.** `eq` on `userName`, `externalId` and `displayName`, joined with `and`. Another filter answers 400 `invalidFilter`. The parser gives a struct with one optional value for each attribute, so no filter text reaches SQL.
18. **Limits.** A body of at most 1 MiB, 1000 members in one request, 100 results in one page, 100,000 users and 10,000 groups in one connection. A request over a limit answers 413 or 429 and changes nothing. A connection has 25 requests each second with a burst of 100, and the answer 429 has `Retry-After`. It bounds the load of one connection. It is not a limit on terminations: a provider that sends the request again gets it applied.
19. **Alerts.** Each change of a connection or a token writes an audit entry, and a notification to the outbox, in the transaction of the change. A failed write ends the change. The scan of the token expiry warns 14 days and 3 days before the expiry. It uses the settings and the marker of the warnings of access tokens, so a restart sends no second warning. Main leaves out a service principal of the installation in this scan, so the kind `scim` has its own branch. The warning goes to the site administrators.
20. **Removals count.** Each termination counts one removal for the connection, also when the person was in no mapped group. Each member that a group loses counts for the group. The limits are those of the removal alert. The alert never stops a removal.
21. **Errors.** An error has the form of RFC 7644 section 3.12. It also has the members `errorCode` and `errorArgs` with the code and the arguments of the catalog. A SCIM client ignores members that it does not know.
22. **A restore.** A restore that keeps the access tables keeps each termination. A restore that replaces them brings back a person that SCIM disabled after the backup, and maybe a token. The provider may never send that termination again. So such a restore suspends each connection and raises an alert. The administrator starts a full provisioning at the provider, and then resumes the connection. The docs page says so.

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
| `GET /api/server/scim-connections` and `/{id}` | 200 with the state, the provider, the principal, the grant, the numbers of decision 5, and each token with its maker, expiry and last use, never its value |
| `PATCH /api/server/scim-connections/{id}` | 200. Changes the name, or resumes a suspended connection |
| `DELETE /api/server/scim-connections/{id}` | 204. Revokes the tokens and ends the memberships of the connection. Disables no person |
| `POST /api/server/scim-connections/{id}/tokens` | 201 with the token. 409 when two live tokens exist |
| `DELETE /api/server/scim-connections/{id}/tokens/{tokenID}` | 204 |
| `GET /api/server/scim-connections/{id}/pending-links` | 200 with each link that waits, and the protected groups of its principal |
| `PUT` and `DELETE /api/server/scim-connections/{id}/pending-links/{userID}` | 204. Confirms or refuses the link. The reach of the caller covers each protected group of the member |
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
CreateUser(ctx context.Context, id ConnectionID, u NewUser, e audit.Entry) (User, error)
GetUser(ctx context.Context, id ConnectionID, user UserID) (User, error)
ListUsers(ctx context.Context, id ConnectionID, f Filter, p Page) ([]User, int64, error)
UpdateUser(ctx context.Context, id ConnectionID, user UserID, p UserPatch, e audit.Entry) (User, error)
TerminateUser(ctx context.Context, id ConnectionID, user UserID, t Termination, e audit.Entry) (Terminated, error)
EnableUser(ctx context.Context, id ConnectionID, user UserID, e audit.Entry) (User, error)
ConfirmLink(ctx context.Context, id ConnectionID, user UserID, e audit.Entry) error

// GroupStore keeps the groups of one connection.
CreateGroup(ctx context.Context, id ConnectionID, g NewGroup, e audit.Entry) (Group, error)
GetGroup(ctx context.Context, id ConnectionID, group GroupID, members bool) (Group, error)
ListGroups(ctx context.Context, id ConnectionID, f Filter, p Page) ([]Group, int64, error)
UpdateGroup(ctx context.Context, id ConnectionID, group GroupID, p GroupPatch, e audit.Entry) (GroupChange, error)
DeleteGroup(ctx context.Context, id ConnectionID, group GroupID, e audit.Entry) (GroupChange, error)
```

Sentinels of `pkg/scim`: `ErrInvalid`, `ErrNotFound`, `ErrUniqueness`, `ErrMutability`, `ErrSuspended`, `ErrPersonRefused`, `ErrDisabledElsewhere`, `ErrLinkPending`, `ErrMappingBlocked`, `ErrLimit`. The last site administrator gives `access.ErrLastSiteAdministrator`.

| NEW error code | Status | When |
| --- | --- | --- |
| `scim.unauthenticated` | 401 | No live token of the connection |
| `scim.connection-suspended` | 503 | The provider is missing, or a restore suspended the connection |
| `scim.provider-unsupported` | 400 | The subject of the provider cannot be an `externalId` |
| `scim.provider-in-use` | 409 | The provider has a connection |
| `scim.token-limit` | 409 | Two live tokens exist |
| `scim.uniqueness` | 409 | The `externalId` or the `userName` exists |
| `scim.mutability` | 400 | A change of `externalId` |
| `scim.invalid-filter`, `scim.invalid-path`, `scim.invalid-value` | 400 | The input is not accepted |
| `scim.person-refused` | 403 | A person of decision 8 |
| `scim.disabled-elsewhere` | 403 | An enable, and another source disabled the person |
| `scim.link-pending` | 403 | A write to a principal whose link waits |
| `scim.mapping-blocked` | 403 | An add to a SCIM group with a blocked mapping |
| `scim.mapping-protected` | 409 | A mapping to a protected group without trust |
| `scim.last-site-administrator` | 409 | A termination of the last one |
| `scim.too-large`, `scim.rate-limited` | 413, 429 | A limit of decision 18 |

Tables, in the baseline of each dialect:

| Table | Columns | Unique |
| --- | --- | --- |
| `scim_connections` | ID, name, home, provider ID, principal ID, state, creator, times | The provider ID, among the rows that are not deleted |
| `scim_users` | connection ID, ID, `external_id`, `user_name`, `user_name_key`, the kept attributes, principal ID, link state, active, times | `external_id` and `user_name_key` in a connection, among the rows that are not deleted |
| `scim_groups` | connection ID, ID, `external_id`, `display_name`, times | The ID in a connection |
| `scim_group_members` | connection ID, group ID, user ID | All three |
| `principal_disables` | principal ID, source kind, source ID, actor, time | The principal, the source kind and the source ID |

A user has the attributes `id`, `externalId`, `userName`, `displayName`, `name`, `emails`, `active` and `meta`. A group has `id`, `externalId`, `displayName`, `members` and `meta`. The pages use `startIndex` and `count`, as RFC 7644 section 3.4.2.4 says.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler | The kind of the token, the connection of the token, the size limit, the strict decode, the content type | No token, a personal token of a site administrator, a SCIM token of another connection, an expired token, a body of 1 MiB and 1 byte, a repeated JSON key, an attribute of no known schema |
| Constructors of `pkg/scim` | The allowlist of attributes, operations and filter terms, the text checks | A filter with a quote, a line feed, `or`, `co` or a nested term; a `PATCH` path of another attribute; a hidden character in each text |
| Service | The grant at the point of use, the persons of decision 8, the links of decision 7, the blocked mappings of decision 13 | A revoked grant; an `externalId` of a break-glass account, a dev person, a local user and a housekeeping subject; `active: true` for a person that an administrator disabled; a termination over a pending link; an add to a group with a blocked mapping |
| Store adapter | The connection ID in each statement, the unique indexes, the disable rows, the checks of the last site administrator and of break-glass in the transaction | The ID of a user of another connection; two creates at once; an enable with another connection; a disable of a break-glass account; a termination of the last site administrator; a second connection for one provider |
| Applier of the group values | Protected and closed groups, the reach of the member, pins, the home of a group | The conformance suite of the applier with the source `scim` |

## Threat model

| STRIDE | Threat | Guard |
| --- | --- | --- |
| Spoofing | A stolen SCIM token adds its thief to a team | It cannot sign in. It can fill a mapped group that is not protected with an existing person, so the docs page says which groups to map. The allowlist narrows where the token works |
| Tampering | A person changes their user name at the provider to the name of an administrator | The pairing never reads `userName` |
| Repudiation | A change with no record | The audit entry is in the transaction of the change |
| Information disclosure | A token reads the persons of the installation | A list shows the users of the connection only. An `externalId` that belongs to a principal of another source answers the same as a new one |
| Tampering | A create links the principal of an administrator, so that a stolen token can disable it | A recorded identity of the same provider links at once: the provider could already end that person. Each other link to a protected member waits |
| Denial of service | A token disables each person | Break-glass accounts and temporary administrators are out of reach, and the last site administrator stays. The alert shows the count. The audit log names each person, and an administrator can enable them again |
| Elevation of privilege | A provider maps itself to an administrator group | Only a person with `server:manage-sign-in` writes a mapping, and a mapping to a protected group needs the trust of the group |

## Failure modes

| Step | Failure | State after |
| --- | --- | --- |
| Create a user | Two creates at once | One row. The other request answers 409 |
| `PATCH` | One operation is refused | No change |
| Termination | The audit write fails | 500 and no change. The provider sends the request again |
| Termination | Maintenance mode is on | The disable works and is in the journal. The memberships end after the maintenance mode. Other writes answer 503 |
| Termination | The person made the only live token | The termination completes. Then the token ends, and an alert says that the sync stopped |
| Termination and sign-in at once | The sign-in read the person before the termination | The start of the session checks the disabled state in the store, and is refused |
| Removal alert | The write of the alert fails after the commit | The removal stays. The next removal tries the alert again |
| Restore that replaces the access tables | A person that SCIM disabled after the backup is enabled | Each connection is suspended, and an alert asks for a full provisioning |
| Mapping of a large group | The server stops | The durable operation continues. The mapping shows `applying` |

## Risks

- A provider that sends another value as `externalId` than its sign-in subject makes a second principal for each person. A termination then disables the wrong record, and the real person keeps the access. The numbers of decision 5 show it, and the docs page asks for the check before the switch-on.
- The recorded requests of the providers can change. The e2e fixtures name the date of the record.
