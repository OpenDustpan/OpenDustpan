## Context

SCIM is a way for an identity provider to write. It makes and disables persons, and it tells the server who is in a team. It never signs a person in, and it never gives a right by itself. This is security code: a wrong pairing disables the wrong person, and a wrong mapping gives rights.

## Decisions

1. **A connection is the unit of trust.** A connection has a server-made ID, a name, a home, one sign-in provider and one service principal. The base URL is `/scim/v2/{connectionID}`. Each SCIM object belongs to one connection, and each read and each write names the connection in its query. So no request can reach an object of another connection.
2. **The right to call is a stored grant.** The create of a connection makes, in one transaction:
   - the connection,
   - its service principal,
   - a grant of the built-in role `scim-provisioner` on the connection, with the administrator as the creator,
   - the first token,
   - the audit entry and the alert.

   The role holds `scim:read` and `scim:write`. An administrator can revoke the grant. Then each route answers 403.
3. **A SCIM token is an access token of the kind `scim`.** The server stores its hash. Its life is at most 365 days. A connection has at most two live tokens, so that a person can change the token with no gap. The token works on the routes of its connection only, and no other route accepts its kind. The IP allowlists apply to it.
4. **The pairing.** The administrator names a sign-in provider that exists. The `externalId` of a user is the subject of the person at that provider, so the subject of the principal is `<provider ID>:<externalId>`. The server never compares `userName` or an email. A change of the provider of a connection is a sensitive action and raises an alert. It does not change the principals that exist.
5. **Users.** A create with an `externalId` that no principal has makes a person with the source `scim`, no grant and no group. When the person signed in before, the SCIM user is linked to that principal, and its source stays. The server keeps the SCIM attributes in a row of the connection, and not in the principal. `externalId` never changes after the create (`mutability`). `externalId` and `userName` are unique in a connection.
6. **Who SCIM cannot write.** The service refuses a principal that is not a person, a break-glass account, a temporary administrator, a dev person, a local user, and each reserved subject. The refusal is 403 with an audit entry. SCIM cannot change `userName` or `emails` of a member of a protected group.
7. **A termination.** `active: false` and `DELETE` do the same in one transaction: they disable the person, add 1 to the session generation, end the memberships of the connection, and write the audit entry. The disable record names the connection. The access tokens stay and do not work, because the person is disabled. With `identity.revokeTokensOnRemoval` on, the transaction revokes them too. After a `DELETE`, the row stays for the history, and a `GET` answers 404. A new create with the same `externalId` starts a new SCIM user for the same principal.
8. **An enable.** `active: true` enables the person only when the disable record names the same connection. For each other disable, the server answers 403 and writes an audit entry. A termination of a person that is already disabled keeps the older disable record, so a later `active: true` cannot undo what an administrator did.
9. **Groups.** A SCIM group is a list of the identity provider: an ID of the server, `displayName`, `externalId` and members. It is not a group of the glossary, and no grant can name it. The administrator maps the ID of a SCIM group to a group with `PutGroupMapping` (source `scim`, source ID = the connection). After each change of members, the service gives the applier the full set of SCIM group IDs of each changed person. The applier decides about protected groups, trust, full sync, suspension and pins. It is the same code as for a sign-in.
   - A refused add does not fail the SCIM request, because one SCIM group can map to more than one group. The audit entry names the group and the rule. This differs from the earlier text, which answered 403. The provider would then retry the whole request and never store the other members.
   - A new mapping applies to the current members at once, in the transaction of the mapping. The delete of a mapping removes the memberships that only it gave.
10. **An atomic `PATCH`.** The service computes the result of all operations in memory from the stored row, checks it, and writes it in one transaction. One refused operation ends the request with no row.
11. **What the clients send.** The operation names have any case. `active` can be a boolean or one of the strings `"True"`, `"False"`, `"true"` and `"false"`. A `PUT` holds the whole user. The server ignores the read-only attributes `id`, `meta` and `groups`, as RFC 7643 section 2.2 says. Each other attribute that the server does not keep answers 400 `invalidValue`, and the error names it. So the administrator sees it and removes it from the mapping of the provider. The docs page lists the attributes to keep. When a recorded request of task 5.2 has an attribute that the provider always sends, this decision changes first.
12. **Filters.** `eq` on `userName`, `externalId` and `displayName`, joined with `and`. Another filter answers 400 `invalidFilter`. The parser gives a struct with one optional value for each attribute, so no filter text reaches SQL.
13. **Limits.** A body of at most 1 MiB, 1000 members in one request, 100 results in one page, 100,000 users and 10,000 groups in one connection. Each connection has its own request limit. A request over a limit answers 413 or 429 and changes nothing. The limit is 25 requests each second with a burst of 100, and the answer 429 has `Retry-After`. It bounds the load of one connection. It is not a limit on terminations: a provider that sends the request again gets it applied.
14. **Alerts.** Each change of a connection or a token writes an audit entry, and a notification to the outbox, in the transaction of the change. A failed write ends the change. The scan of the token expiry warns 14 days and 3 days before the expiry. It uses the settings and the marker of the warnings of access tokens, so a restart sends no second warning.
15. **Removals count.** After the commit, the service calls the removal alert with the source kind `scim-token` and the ID of the connection, once for each group that lost a member.

## Structure

- `scim.Filter`, `scim.UserPatch` and `scim.GroupPatch` have unexported fields and one constructor each. The store takes only these types, so no raw text of a request reaches it.
- The store methods take a `scim.ConnectionID`. No method reads or writes a user or a group by its ID alone.
- A SCIM group has its own table and its own ID type. A grant and a mapping target name a group of `pkg/principal`, so a SCIM group cannot get a grant.
- The service has no method that sets a principal enabled. It calls one store method with the connection, and the statement holds the condition of decision 8.

Packages: the port and the types in `pkg/scim`, its suite in `pkg/scim/scimtest`, the service in `internal/scimsvc`, the wire format and the routes in `internal/api/scim`, and the adapters in `internal/store/sqlite` and `internal/store/postgres`.

A write of the installation home has no namespace fence, as the other writes of installation principals. The connection ID in the statement takes its place.

## Contract

Management routes. Each needs `server:manage-sign-in`, and each change needs a fresh step when `freshAuthEnabled` is on.

| Method and path | Answer |
| --- | --- |
| `POST /api/server/scim-connections` | 201 with the connection, the base URL and the token. The token shows once |
| `GET /api/server/scim-connections` and `/{id}` | 200 with the provider, the principal, the grant, and each token with its expiry and last use, never its value |
| `PATCH /api/server/scim-connections/{id}` | 200. Changes the name or the provider |
| `DELETE /api/server/scim-connections/{id}` | 204. Revokes the tokens and ends the memberships of the connection. Disables no person |
| `POST /api/server/scim-connections/{id}/tokens` | 201 with the token. 409 when two live tokens exist |
| `DELETE /api/server/scim-connections/{id}/tokens/{tokenID}` | 204 |
| `GET /api/server/scim-connections/{id}/groups` | 200 with the SCIM groups, their IDs and their mappings |
| `PUT` and `DELETE /api/server/scim-connections/{id}/groups/{scimGroupID}/mappings/{groupID}` | 204 |

SCIM routes. Each needs `scim:read` or `scim:write` on the connection.

| Path under `/scim/v2/{connectionID}` | Methods |
| --- | --- |
| `/ServiceProviderConfig`, `/ResourceTypes`, `/Schemas` | `GET` |
| `/Users`, `/Groups` | `GET`, `POST` |
| `/Users/{id}`, `/Groups/{id}` | `GET`, `PUT`, `PATCH`, `DELETE` |

A sign-in provider that a connection names cannot be deleted: the delete answers 409 and names the connection.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler | The kind of the token, the connection of the token, the size limit, the strict decode, the content type | No token, a personal token of a site administrator, a SCIM token of another connection, an expired token, a body of 1 MiB and 1 byte, a repeated JSON key, an unknown attribute |
| Constructors of `pkg/scim` | The allowlist of attributes, operations and filter terms, the text checks | A filter with a quote, a line feed, `or`, `co` or a nested term; a `PATCH` path of another attribute; a hidden character in each text |
| Service | The grant at the point of use, the persons of decision 6, the rule of decision 8 | A revoked grant; an `externalId` of a break-glass account, a dev person, a local user and a housekeeping subject; `active: true` for a person that an administrator disabled |
| Store adapter | The connection ID in each statement, the unique indexes, the condition of the enable, the break-glass check in the transaction | The ID of a user of another connection; two creates at once; an enable with another connection; a disable of the last break-glass account |
| Applier of the group values | Protected and closed groups, pins, the home of a group | The conformance suite of the applier with the source `scim` |

## Threat model

| STRIDE | Threat | Guard |
| --- | --- | --- |
| Spoofing | A stolen SCIM token adds its thief to a team | It cannot sign in. It can fill a mapped group that is not protected with an existing person, so the docs page says which groups to map. The allowlist narrows where the token works |
| Tampering | A person changes their user name at the provider to the name of an administrator | The pairing never reads `userName` |
| Repudiation | A change with no record | The audit entry is in the transaction of the change |
| Information disclosure | A token reads the persons of the installation | A list shows the users of the connection only. An `externalId` that belongs to a principal of another source answers the same as a new one |
| Denial of service | A token disables each person | Break-glass accounts and temporary administrators are out of reach. The alert shows the count. The audit log names each person, and an administrator can enable them again |
| Elevation of privilege | A provider maps itself to an administrator group | Only a person with `server:manage-sign-in` writes a mapping, and a protected group refuses the add unless it trusts the provider |

## Failure modes

| Step | Failure | State after |
| --- | --- | --- |
| Create a user | Two creates at once | One row. The other request answers 409 |
| `PATCH` | One operation is refused | No change |
| Termination | The audit write fails | 500 and no change. The provider sends the request again |
| Termination | Maintenance mode is on | The disable works, as each revocation. Other writes answer 503 |
| Removal alert | The write of the alert fails after the commit | The removal stays. The next removal tries the alert again |
| Restore of a backup | A person that SCIM disabled after the backup | The journal of revocations disables the person again |

## Risks

- A provider that sends another value as `externalId` than its sign-in subject makes a second principal for each person. The docs page gives the claim to choose for Entra ID and Okta, and the create of a connection shows an example of the subject that the server will build.
- The recorded requests of the providers can change. The e2e fixtures name the date of the record.
