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

   The role holds `scim:read` and `scim:write`. An administrator can revoke the grant. Then each route answers 403. The connection is a new kind of grant object. The parser of object references, the access review and the reach rules know the kind. The service principal of a connection gets no other token, no other grant, no trust rule and no group. It is deleted only with its connection, so the routes of the principals refuse its disable and its delete. After a revoke, an administrator can give the role `scim-provisioner` on the same connection again, and no other grant.
   - The caller needs `server:manage-sign-in`, and `principal:manage-tokens` on the new service principal for the token. The check of decision 3 uses the second action, so a caller without it would make a token that stops at its first use. Each later create of a token needs both actions too.
   - A token can fill each mapped group. So the create of a token, and the resume of a connection, need a caller whose reach covers the reach of each mapped group. The store checks it in the transaction. Else the answer is 403 `scim.reach-too-small` with a denied audit entry. The revoke of a token has no such rule, so a fast stop always exists. The bootstrap admin token passes each check of the reach, as on main.
   - The connection gets a right over each person that it links: it can disable the person at once. The answer to the create, its alert and the docs page say so. Before, an OpenID Connect provider could only refuse the next sign-in.
3. **A SCIM token is an access token of the kind `scim`.** The server stores its hash. Its life is at most 365 days. A connection has at most two live tokens. The token works on the routes of its connection only, and no other route accepts its kind. The IP allowlists apply to it. The end of an unused access token after its time of inactivity applies too. A provider can be quiet for a long time, and the next termination would then fail. So the server warns 14 days and 3 days before that end too.
   - A SCIM token ends when its maker loses the last act-as path, as each service token does. The check at each use covers the kind `scim`.
   - So a termination of the maker completes first, and then ends the token. The server raises an alert that says that the sync stopped and how to make a new token.
   - A second administrator can make the second token before the first person leaves. The connection names the maker of each token, and shows when all live tokens have one maker.
4. **The pairing.** The administrator names a sign-in provider that exists. The `externalId` of a user is the subject of the person at that provider, so the subject of the principal is `<provider ID>:<externalId>`. The server compares it byte for byte. It never compares `userName` or an email. An `externalId` that makes a subject of more than 255 bytes answers 400, as a sign-in refuses it.
   - Microsoft Entra ID is not supported yet. The server takes the subject of an OIDC sign-in from the claim `sub`. Entra ID makes another `sub` for each application, so SCIM cannot send it. A termination would then disable no one who signs in. The docs page says this. The create of a connection answers 400 for a provider whose issuer is a known issuer of Entra ID.
   - Before enabling provisioning, prove the provider pairing with an actual tenant. Bind the connection, provider, immutable subject and principal ID. Keep unverified pairings disabled. Test Okta externalId against the actual sign-in subject, renamed and recreated users and two providers with equal identifiers. A suspension in Okta can send no event. Document the independent offboarding path.
5. **A check of the pairing before the switch-on.** The connection shows three numbers: the SCIM users, the ones whose principal signed in through the provider, and the ones that never signed in. The docs page tells the administrator to provision one person who already signs in, and to see that person in the second number, before they provision more. A principal counts as signed in when its subject has the ID of the provider and the time of its last sign-in is set. This reads the principal only, so it does not need a stored session. The numbers inform a person. No rule reads them.
6. **Users.** A create with an `externalId` that no principal has makes a person with the source `scim`, no grant and no group. The server keeps the SCIM attributes in a row of the connection, and not in the principal. `externalId` never changes after the create (`mutability`). RFC 7643 lets a client change it. This server does not, because it is the key. `externalId` and `userName` are unique in a connection. `externalId` is compared exactly, and `userName` without regard to case, as RFC 7643 says.
   - A create with no `externalId` answers 400 `invalidValue`. A create with no `active` counts as `active: true`.
   - A create with `active: false` makes a disabled person. When the principal exists, it is a termination with each guard of decision 10.
   - A create with `active: true` for a person that the same connection disabled is an enable of decision 11.
   - A `PUT` with no `externalId` keeps the stored value, because the documented `PUT` of Okta has none. Another value answers 400 `mutability`.
   - A `PUT` with no `active` keeps the stored value. A `remove` of `active` answers 400, so no request enables a person by an omission.
   - A create for a person that another source disabled answers 201 with `active: false`. It enables no one.
   - Each write finds the principal by its subject in the transaction, not by a stored ID alone. When an administrator deleted the principal, the SCIM user has none. A later `active: true` makes a new person with no grant. When a principal with another ID has the subject now, the rules of decision 7 run again for it.
   - When no principal has the subject of a sign-in and an inactive or deleted SCIM user of the provider has it, and no active SCIM user of the provider has it, the server refuses the sign-in. So a delete of the principal does not undo a termination. The transaction that makes the principal checks it. A deleted connection keeps its inactive users for this check, so its delete does not bring a person back. When a principal exists, only its disable rows decide. So an administrator who enables the person, or makes the principal again, brings the person back.
7. **Links to a principal that exists.** A link gives the connection the right to disable the person and to put the person in mapped groups. The server decides in the transaction of the create, from the reach of the principal.
   - **A person with no protected rights.** The link applies at once. The site administrator who made the connection gave this right.
   - **A person with protected rights.** The person is in a protected group, or the reach of the principal holds a sensitive action that is not confined to one namespace. A direct grant counts, and so does an act-as path. The function is the one that decides whether a group is protected. A group with a data role on the whole installation counts too, because the owner decided it (see the ADR check). Main does not count it yet, so this part waits for the change that adds it. A reach that the server cannot read counts as protected.
   - The server refuses the create for a person with protected rights: 403 `scim.protected-person`, with a denied audit entry. There is no SCIM user and no link, so the provider has no user to deactivate. A stolen SCIM token cannot disable an administrator in this way.
   - The provider may still believe that it manages this person. So the connection lists each refused person in `refusedUsers`, with the subject, the name and the time. One critical notification for each subject, by the rule of decision 19, says that a person must disable this account by hand when the person leaves. A repeated create changes the time only. The list ends when the create works, or when an administrator removes the entry.
   - ADR 491 approves pending links with escalation in `scim-links-to-protected-members`. Until that change ships, refuse the link and require an independent disable path. Use the same protected-group and trust checks as ADRs 470 and 479.
   - A person who has a link and gets protected rights later keeps the link, and a termination applies at once. The connection lists these persons in `protectedUsers`, which the server computes at each read. The docs page says that the token of the connection can disable them.
8. **Who SCIM cannot write.** The service refuses a principal that is not a person, a break-glass account, a temporary administrator, a dev person, a local user, and each reserved subject. The refusal is 403 with an audit entry. When the refused request is a termination of a linked person, the person keeps the access. So the server also stores it in `unappliedTerminations` and sends one critical notification. SCIM cannot change `userName` or `emails` of a person with protected rights, by the test of decision 7. When a request holds such a change and also `active: false`, the termination applies and the audit entry names the change that did not happen.
9. **The disable record.** Main keeps one time for a disabled principal, with no source. This change adds the table `principal_disables`: the principal, the source kind, the source ID, the actor and the time. A principal has at most one row for each source. `disabled_at_ms` of the principal is the earliest time of the rows, and only the operations on the rows write it. A time with no row counts as a row of an administrator, so SCIM cannot enable the person.
   - Each code path that disables a principal writes its row: an administrator, the disable of a break-glass account with its notice, the inactivity of tokens, a directory that reports a disabled person at a sign-in, the end of a temporary administrator, the replays of a restore, and SCIM.
   - An administrator can disable a person that SCIM already disabled. This adds a row, so SCIM cannot enable the person.
   - An enable by an administrator or by SCIM sets the time of the last activity of the principal, so the rule for inactive persons does not disable the person again at once.
   - An enable by an administrator removes all rows. The SCIM user keeps `active: false` until the provider sends another value. A later termination from the provider disables the person again. A repeat of `active: false` is such a termination, also when the stored value is already `false`. While the SCIM user is inactive, the person gets no mapped group from the connection.
10. **A termination.** `active: false` and `DELETE` do the same in one transaction: they add the disable row of the connection, set the SCIM user inactive, add 1 to the session generation, end the memberships of the connection, and write the audit entry. In a protected group, the end is a suspension, unless full sync is on. The same holds for the delete of a mapping, of a SCIM group and of a connection. The access tokens stay and do not work, because the person is disabled. With `identity.revokeTokensOnRemoval` on, the transaction revokes them too. The setting applies also to a person that a directory reports as disabled at a sign-in. After a `DELETE`, the row stays for the history, and a `GET` answers 404. A new create with the same `externalId` starts a new SCIM user for the same principal.
    - It needs its own store method. The disable of the API refuses each break-glass account with another error, needs the reach of the caller, and does not add to the session generation.
    - **The guard of the last site administrator.** SCIM uses the guard of main (`guardSiteAdministrator`) with no rule of its own. The guard runs in the transaction, under the lock of the other checks of administrators. It refuses a change that leaves no site administrator when one existed before. It also refuses a change when a lasting one existed before it and none exists after it. A lasting site administrator is enabled, has the role with no end, is no temporary administrator, and can sign in. A break-glass account with a working passkey counts. One with no passkey does not. The bug fix of the count on main comes before part 3.
    - When no lasting one exists before the change, an ordinary termination applies. So a leaver never keeps the access because of a fault in the administrators. An alert says that no lasting site administrator exists.
    - A refused last-administrator termination answers 409 `scim.last-site-administrator`. Record the denied audit entry and remaining access in `unappliedTerminations`. Page the site administrators immediately. Retry automatically when another lasting administrator can sign in. Require an independent responder with sufficient reach and evidence to dismiss a false match. A later enable cannot erase the incident.
    - With a break-glass account that works, a mass termination can disable each other site administrator. That is the intent: each termination is real, a break-glass account is the way back, and the removal alert fires. The docs page says so.
    - SCIM writes to no break-glass account, so no SCIM request changes the number of working break-glass accounts. The operation of decision 12 and each delete of a mapping also skip a break-glass account, with an audit entry, and check that two working accounts remain in the same transaction. This is a second layer.
    - A termination works in maintenance mode. Record the principal and connection in the `scim-termination` journal. Replay preserves the disable even when the restored connection is gone. Never skip known revocations to recover an administrator. Use the recovery procedure of ADR 461.
    - The revoke of a SCIM token and the delete of a connection work in maintenance mode too, each with its journal entry. A `PATCH` can enable or disable, so the store decides it by its content and not by its route.
11. **An enable.** `active: true` removes the disable row of the connection. When another row exists, the server answers 403, changes nothing and writes an audit entry. The row of the connection stays too, so the answer is the same after each repeat. An enable also runs the test of decision 7 in the transaction, because the grants and the tokens of the person work again. For a person with protected rights, the server answers 403 `scim.protected-person`, changes nothing, writes a denied audit entry and sends one notification. A person whose reach covers these rights enables the principal. The test runs only when the request would remove a disable row. When the person is enabled already, `active: true` sets the SCIM user active and applies the stored groups. So a person that an administrator enabled does not fail each update for ever. In the same transaction, the server applies the SCIM groups of the person again from the stored lists. A membership that is suspended in a protected group stays suspended. A group whose mapping is blocked is skipped, with an audit entry and an alert, and the enable works.
12. **Groups.** A SCIM group is a list of the identity provider: an ID of the server, `displayName`, `externalId` and members. It is not a group of the glossary, and no grant can name it. The administrator maps the ID of a SCIM group to a group with `PutGroupMapping` (source `scim`, source ID = the connection). After each change of members, the service gives the applier the full set of SCIM group IDs of each changed person. The applier decides about trust, full sync, suspension and pins. It also checks that the reach of the member covers the delegation of the group. It is the same code as for a sign-in, and it takes at most 1000 values for one person. A request that puts a person in more SCIM groups answers 413.
    - The delete of a SCIM group ends its mappings and the memberships that only they gave, with the guard of the last site administrator and the check of the break-glass accounts. It does not need the reach, because it only reduces access. When the guard refuses it, the answer is 409 and nothing changes. A new SCIM group gets a new ID, so an administrator maps it again. An alert says that a mapped group is gone.
    - A `PUT` of a group with no `members` keeps the members. A `PUT` with an empty array removes all of them.
    - The list of the provider and the memberships are two things. The server always stores the member in the SCIM group. When the person is disabled, the applier does not run for this person, and an audit entry says so. The enable applies the stored list. So one disabled person never makes a group request fail.
    - Main opens a transaction in the applier, does nothing without a mapping, and refuses a disabled person. This change gives it the transaction of the caller, and a second operation "end each membership of this source" that needs no mapping and accepts a disabled person.
13. **Protected groups.** The identity provider cannot add a member to a protected group that does not trust it.
    - The write of a mapping to such a group answers 409. The error names the trust setting of the group.
    - The write of a mapping also needs a caller whose reach covers the whole reach of the group. A mapping adds members, so without this rule a caller with `server:manage-sign-in` could fill a group that has more rights than the caller. The store runs the check in its transaction. Else the answer is 403 `scim.reach-too-small`, with a denied audit entry.
    - The write of a mapping also checks the maker of each live token of the connection, because the maker can know the value of the token. When the reach of a maker does not cover the reach of the group, the answer is 409 `scim.token-maker-reach` and names the token. A person revokes that token first. When a mapped group gets more reach or the trust later, the transaction of that change compares the reach of each maker again. The connection then lists the token in `tokensWithLessReach`, and an alert goes out. The same comparison runs when the maker loses reach. A change of a grant, a role or a membership that leaves the maker with less reach than a mapped group revokes the token in the same transaction. The check at each use of the token compares it too. An alert says that the sync stopped and how to make a new token.
    - A token that the bootstrap admin token made passes this check. A maker whose reach the store cannot read does not pass. The delete of a mapping does not check the makers.
    - A person who gives a mapped group a new grant needs the right to give that grant. This is the rule of each grant, and the mapping changes nothing.
    - When a mapped group becomes protected or loses its trust later, the mapping is blocked. The API shows the state, and an alert names the group and the mapping. The server computes the state at each read and at each add from the reach of the group, so no stored state can be wrong. A transaction that changes a grant, a role or a trust compares the state before and after, and writes the alert.
    - A grant that makes a group protected while SCIM members are in it needs a decision about the trust in the same request. The open change `refuse-protecting-grant-without-trust-decision` builds this rule for each member of an identity provider, and this change depends on it.
    - A request that adds a member to a SCIM group with a blocked mapping gets a SCIM error (403), and changes nothing. When the request also had removals, the alert names each removal that did not happen.
    - A request that only removes members always works. A `PUT` of a group counts as the difference to the stored members.
    - A termination is a request for a user, and no blocked mapping stops it.
14. **Changes of a mapping.** A new mapping applies to the members that exist. The delete of a mapping removes the memberships that only it gave, also for the last mapping. It runs the guard of decision 10 at the end of the transaction, for the applier too, and else answers 409 and changes nothing. For a protected group, it needs the same reach as the write. Up to 1000 members, this is in the transaction of the change. For more, a durable operation applies batches of 100 persons, and the mapping shows `applying` with the count of persons left. A SCIM group has at most 10,000 members.
15. **An atomic `PATCH`.** The service computes the result of all operations in memory from the stored row, checks it, and writes it in one transaction. One refused operation ends the request with no change.
16. **What the clients send.** Attribute names, schema URNs, operation names and filter operators have any case, as RFC 7643 section 2.1 and RFC 7644 section 3.10 say. Two keys that differ only in case are a repeated key and answer 400. A path with the full URN of the schema works as the short one. `active` can be a boolean or one of the strings `"True"`, `"False"`, `"true"` and `"false"`. A `PUT` holds the whole user, except `active`.
    - The server ignores each attribute of the core and enterprise schemas of RFC 7643 that it does not keep, for example `password`, `locale`, `groups` and `title`. It never stores, logs or audits their values, and no answer shows them. Okta documents a create that always holds `password`, so a refusal would stop each create. RFC 21 proposed a refusal.
    - An attribute of no known schema answers 400 `invalidValue`, and the error names it.
    - A member can hold `value`, `display`, `type` and `$ref`. The server reads `value` only.
    - A `PATCH` operation can have no path and an object as its value. The path can be an attribute that the server keeps, a sub-attribute of `name`, `emails[type eq "work"].value` or `members[value eq "<id>"]`.
    - A `remove` of `members` with an array as its value removes only those members. A `remove` of `members` with no array and no filter removes all of them.
    - A read-only attribute in a `PUT` or a create is ignored. A `PATCH` value of a group can hold the `id` of the same group, as Okta sends it for a new name. Another `id` answers 400 `mutability`.
    - The content type is `application/scim+json` or `application/json`. A `PATCH` of a user answers 200 with the user. A `remove` with a filter that finds nothing answers 204 for a group and changes nothing.
    - `excludedAttributes=members` works on the group routes. A `PATCH` of a group answers 204.
17. **Filters.** `eq` on `userName`, `externalId` and `displayName`, joined with `and`. `displayName` and `userName` compare without regard to case. Another filter answers 400 `invalidFilter`. The parser gives a struct with one optional value for each attribute, so no filter text reaches SQL.
18. **Limits.** A body of at most 1 MiB, 1000 members in one request, 100 results in one page, 100,000 users and 10,000 groups in one connection. A request over the limit of the body or of the members answers 413. A create over the number of users or groups answers 429. Rows that are deleted do not count. Nothing changes. A connection has 25 requests each second with a burst of 100, and the answer 429 has `Retry-After`. The limit counts a request after its token is accepted, so a stranger who knows the URL cannot use it up. A request with no valid token uses the budget of failed tokens of its source address (`internal/authgate`). A stranger who sends from the same address as the provider can delay a request, and the provider must then send it again. The docs page says so. A 429 writes one audit entry for a series, with the count. Each other refusal writes its own entry. The limit bounds the load of one connection. It is not a limit on terminations: a provider that sends the request again gets it applied.
18a. **An expired token.** Refuse every use with 401. Write the denied entry once per verified token ID and expiry, independently of scheduled warnings. In both SQL stores add `scim_expired_denials(token_id TEXT, expires_at_ms BIGINT, PRIMARY KEY (token_id, expires_at_ms))` (SQLite INTEGER for Unix milliseconds). Insert the key and append the denied entry in one transaction. A duplicate key skips only this entry. An audit failure rolls back the insert so the next request can retry. Keep the key until the expired token is removed. Never store the bearer value. An unknown token cannot reserve a key.
19. **Alerts.** The server sends at most one notification for each connection, kind and object in 24 hours. The audit log and the API show each repeat. This holds only for refused persons, refused terminations, refused enables and blocked mappings. A dismiss, an apply or a removal from a list ends the period, so the next event sends one again. A change of a connection, a token or a mapping always sends one. Each change of a connection or a token writes an audit entry, and a notification to the outbox, in the transaction of the change. A failed write ends the change. The scan of the token expiry warns 14 days and 3 days before the expiry. It uses the settings and the marker of the warnings of access tokens, so a restart sends no second warning. Main leaves out a service principal of the installation in this scan, so the kind `scim` has its own branch. The warning goes to the site administrators.
20. **Removals count.** Each membership that a SCIM request ends counts one, for the connection and for its group. A termination that ends no membership counts one for the connection. So a termination of a person in one mapped group counts one, and not two. The removal log gets a record with no group for this case. This record counts for the limit of 10 members only, and never for the limit of 20 percent, which needs the size of a group. The notification then has a text with no group. A repeated termination of a person who is already ended counts nothing. The limits are those of the removal alert. The alert never stops a removal. The source kind `scim-token` gets the name `scim-connection`, because its ID is the ID of a connection.
21. **Errors.** An error has the form of RFC 7644 section 3.12. It also has the members `errorCode` and `errorArgs` with the code and the arguments of the catalog. A SCIM client ignores members that it does not know.
22. **A restore.** `principal_disables` and each table of this change belong to the access tables of a backup. So a restore that keeps the access tables keeps each termination. A restore that replaces them brings back a person that SCIM disabled after the backup, and maybe a token that a person revoked. The provider may never send that termination again. So the transaction that swaps the tables does these steps:
    - Compare live disable, revocation and pending incident rows by stable identity in the swap transaction. Keep disabled or deleted principals disabled and revoked tokens unusable. Missing mappings or ambiguous subject reuse require quarantine. Preserve pending cases and assign a responder even when the backup lacks the original connection.
    - A failed required comparison stops the swap. Do not recover from that error by continuing with the backup alone. For total loss use the isolated procedure and audited reopening of ADR 461 decision 16.
    - It revokes each SCIM token.
    - It sets each connection to `suspended`, and each SCIM route answers 503 or 401. One critical notification names the connection and says that it does not know which terminations it missed.
    - The administrator looks at the mappings and the grant, which the answer lists, makes a new token and resumes the connection. Both need the reach of decision 2. Its state is then `reconciling`: it accepts requests, and it lists each active user that no request has named since the restore.
    - Keep uncertain access unavailable. Require full provisioning or independent evidence for each decision. A read, a missing user in a partial sync or an old active flag cannot release quarantine. An independent administrator records the evidence and decision. A missing connection needs the same review. Resume full service only after the list is empty.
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

Management routes. Each needs `server:manage-sign-in`, the create of a token needs `principal:manage-tokens` too, and each change needs a fresh step when `freshAuthEnabled` is on.

| Method and path | Answer |
| --- | --- |
| `POST /api/server/scim-connections` | 201 with the connection, the base URL and the token. The token shows once |
| `GET /api/server/scim-connections` and `/{id}` | 200 with the state, the provider, the principal, the grant, the numbers of decision 5, `refusedUsers`, `protectedUsers`, `unappliedTerminations`, and each token with its maker, expiry and last use, never its value |
| `PATCH /api/server/scim-connections/{id}` | 200. Changes the name, or resumes a suspended connection. A resume gives 403 `scim.reach-too-small` (decision 2). 409 when its provider is missing |
| `DELETE /api/server/scim-connections/{id}` | 200 with `endedMemberships`. Revokes the tokens and ends the memberships of the connection. Disables no person. The reach of the caller covers each protected group that a mapping names, else 403 `scim.reach-too-small`. 409 when `unappliedTerminations` is not empty, or when the guard of the last site administrator refuses |
| `POST /api/server/scim-connections/{id}/tokens` | 201 with the token. 403 `scim.reach-too-small` (decision 2). 409 when two live tokens exist |
| `DELETE /api/server/scim-connections/{id}/tokens/{tokenID}` | 204 |
| `POST /api/server/scim-connections/{id}/users/{userID}/termination` | 204. Applies a termination of `unappliedTerminations`. 404 when there is none, 409 when the guard refuses |
| `DELETE /api/server/scim-connections/{id}/users/{userID}/termination` | 204 for an independently verified false match with a reason and evidence. 403 for self-dismissal or insufficient reach. Preserve the event history. |
| `DELETE /api/server/scim-connections/{id}/refused-users/{refusedID}` | 204. Removes the entry of the list. Gives no link. It needs a reach that covers the person, and a person cannot do it for the own user. Else 403 `scim.reach-too-small` with a denied audit entry. A critical notification names the caller and the person |
| `GET /api/server/scim-connections/{id}/unconfirmed-users` | 200 with the users of the state `reconciling` |
| `POST /api/server/scim-connections/{id}/unconfirmed-users/{userID}` | 204. The body is `{"action":"keep"}` or `{"action":"end"}`. The reach of the caller covers the person for both. A person cannot `keep` the own user. Else 403 `scim.reach-too-small` with a denied audit entry. A `keep` sends a critical notification that names the caller and the person |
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
SetConnectionState(ctx context.Context, id ConnectionID, s ConnectionState, check ConnectionCheck, e audit.Entry) error
CreateToken(ctx context.Context, id ConnectionID, t NewToken, check ConnectionCheck, e audit.Entry) (Token, error)
RevokeToken(ctx context.Context, id ConnectionID, token TokenID, e audit.Entry) error
DeleteConnection(ctx context.Context, id ConnectionID, check ConnectionCheck, e audit.Entry) (ConnectionDeleted, error)

// UserStore keeps the users of one connection.
CreateUser(ctx context.Context, id ConnectionID, u NewUser, check PersonCheck, e audit.Entry) (User, error)
GetUser(ctx context.Context, id ConnectionID, user UserID) (User, error)
ListUsers(ctx context.Context, id ConnectionID, f Filter, p Page) ([]User, int64, error)
UpdateUser(ctx context.Context, id ConnectionID, user UserID, p UserPatch, check PersonCheck, e audit.Entry) (User, error)
TerminateUser(ctx context.Context, id ConnectionID, user UserID, e audit.Entry) (Terminated, error)
EndUnconfirmedUser(ctx context.Context, id ConnectionID, user UserID, check CallerCheck, e audit.Entry) (Terminated, error)
EnableUser(ctx context.Context, id ConnectionID, user UserID, check PersonCheck, e audit.Entry) (User, error)
StoreRefusedUser(ctx context.Context, id ConnectionID, r RefusedUser, e audit.Entry, n notify.Notification) error
ListRefusedUsers(ctx context.Context, id ConnectionID) ([]RefusedUser, error)
DeleteRefusedUser(ctx context.Context, id ConnectionID, refused RefusedID, check CallerCheck, e audit.Entry, n notify.Notification) error
StoreUnappliedTermination(ctx context.Context, id ConnectionID, user UserID, e audit.Entry, n notify.Notification) error
DismissTermination(ctx context.Context, id ConnectionID, user UserID, check CallerCheck, e audit.Entry, n notify.Notification) error
ListUnconfirmedUsers(ctx context.Context, id ConnectionID) ([]User, error)
KeepUser(ctx context.Context, id ConnectionID, user UserID, check CallerCheck, e audit.Entry, n notify.Notification) error
CountPairing(ctx context.Context, id ConnectionID) (Pairing, error)

// GroupStore keeps the groups of one connection.
CreateGroup(ctx context.Context, id ConnectionID, g NewGroup, e audit.Entry) (Group, error)
GetGroup(ctx context.Context, id ConnectionID, group GroupID, members bool) (Group, error)
ListGroups(ctx context.Context, id ConnectionID, f Filter, p Page) ([]Group, int64, error)
UpdateGroup(ctx context.Context, id ConnectionID, group GroupID, p GroupPatch, e audit.Entry) (GroupChange, error)
DeleteGroup(ctx context.Context, id ConnectionID, group GroupID, e audit.Entry) (GroupChange, error)
PutMapping(ctx context.Context, id ConnectionID, group GroupID, target string, check MappingCheck, e audit.Entry) (MappingState, error)
DeleteMapping(ctx context.Context, id ConnectionID, group GroupID, target string, check CallerCheck, e audit.Entry) error
ListMappings(ctx context.Context, id ConnectionID) ([]Mapping, error)
```

`PersonCheck`, `CallerCheck`, `MappingCheck` and `ConnectionCheck` are functions that the store calls in its transaction, with the reach that it read there. The service gives the functions. So a right that the person or the group gets during the request cannot pass unchecked. A method refuses a nil function. For a dismiss, a `keep` and the delete of a refused user, the store also compares the ID of the caller with the person. For the dismiss of the own termination, it counts the other lasting site administrators in the transaction. In `DeleteMapping`, `person` of the check is the reach of the group. The mappings are the group mappings of `pkg/principal` with the source `scim`. A durable operation holds the progress of `applying`.

Sentinels of `pkg/scim`: `ErrInvalid`, `ErrNotFound`, `ErrUniqueness`, `ErrMutability`, `ErrSuspended`, `ErrPersonRefused`, `ErrDisabledElsewhere`, `ErrProtectedPerson`, `ErrReachTooSmall`, `ErrTokenMakerReach`, `ErrMappingProtected`, `ErrMappingBlocked`, `ErrLimit`. The last site administrator gives `access.ErrLastSiteAdministrator`.

```go
// PersonCheck returns ErrProtectedPerson for a person with protected rights.
type PersonCheck func(person principal.Principal, reach access.Reach) error

// CallerCheck returns ErrReachTooSmall when caller does not cover person.
type CallerCheck func(caller, person access.Reach) error

// MappingCheck returns ErrReachTooSmall, ErrMappingProtected or ErrTokenMakerReach.
// makers holds the reach of the maker of each live token.
type MappingCheck func(group principal.Group, caller, target access.Reach, makers map[TokenID]access.Reach) error

// ConnectionCheck returns ErrReachTooSmall. The store gives one reach for each mapped group.
type ConnectionCheck func(caller access.Reach, mapped []access.Reach) error
```

The connection, as `GET /api/server/scim-connections/{id}` gives it. Each time is in RFC 3339, in UTC. The answer to the create has the same object with `token` as an added member.

```json
{
  "id": "scim_01", "name": "Okta", "home": "installation", "state": "active",
  "provider": "corp", "baseUrl": "https://state.example.com/scim/v2/scim_01",
  "principalId": "prn_01", "grantId": "grt_01", "createdBy": "prn_02",
  "createdAt": "2026-12-23T10:00:00Z",
  "tokens": [{"id": "tok_01", "createdBy": "prn_02", "createdAt": "2026-12-23T10:00:00Z",
    "expiresAt": "2027-12-23T10:00:00Z", "lastUsedAt": null}],
  "oneTokenMaker": true, "tokensWithLessReach": [],
  "users": {"total": 3, "signedIn": 1, "neverSignedIn": 2},
  "refusedUsers": [{"id": "ref_01", "externalId": "00u1", "userName": "ada", "lastAt": "2026-12-23T10:00:00Z"}],
  "protectedUsers": [{"id": "usr_01", "principalId": "prn_03", "userName": "grace"}],
  "unappliedTerminations": [{"userId": "usr_01", "principalId": "prn_03", "userName": "grace",
    "reason": "scim.last-site-administrator", "at": "2026-12-23T10:00:00Z"}]
}
```

The body of the create is `{"name":"Okta","provider":"corp","tokenDays":365}`. The body of a new token is `{"days":365}`, and its answer is `{"id","expiresAt","token"}`. The body of the change is `{"name":"..."}` or `{"state":"reconciling"}`.

A SCIM user. `Location` of a create is the same URL as `meta.location`, as RFC 7644 section 3.3 needs.

```json
{
  "schemas": ["urn:ietf:params:scim:schemas:core:2.0:User"],
  "id": "usr_01", "externalId": "00u1", "userName": "ada", "displayName": "Ada",
  "name": {"givenName": "Ada", "familyName": "Byron"},
  "emails": [{"value": "ada@example.com", "type": "work", "primary": true}],
  "active": true,
  "meta": {"resourceType": "User", "created": "2026-12-23T10:00:00Z", "lastModified": "2026-12-23T10:00:00Z",
    "location": "https://state.example.com/scim/v2/scim_01/Users/usr_01"}
}
```

A SCIM group has the schema `urn:ietf:params:scim:schemas:core:2.0:Group`, and `members` holds `{"value":"usr_01","display":"Ada"}`. A list has the schema `urn:ietf:params:scim:api:messages:2.0:ListResponse` with `totalResults`, `startIndex`, `itemsPerPage` and `Resources`. An error has the schema `urn:ietf:params:scim:api:messages:2.0:Error` with `status` as a text, `scimType`, `detail`, `errorCode` and `errorArgs`.

`user_name_key` is `strings.ToLower` of the `userName` after the Unicode form NFC. `scim:read` and `scim:write` have the family of the sign-in administration, and the kind of the connection counts as the whole installation. So the reach rules fail closed for them.

| NEW error code | Status | When |
| --- | --- | --- |
| `scim.unauthenticated` | 401 | No live token of the connection |
| `scim.connection-suspended` | 503 | The provider is missing, or a restore suspended the connection |
| `scim.provider-unsupported` | 400 | The subject of the provider cannot be an `externalId` |
| `scim.provider-in-use` | 409 | The provider has a connection |
| `scim.token-limit` | 409 | Two live tokens exist |
| `scim.not-found` | 404 | No such connection, token, user, group or mapping, or it belongs to another connection |
| `scim.principal-reserved` | 409 | A token, a grant, a trust rule or a group for the service principal of a connection |
| `scim.reach-too-small` | 403 | The reach of the caller does not cover the group of a mapping, each mapped group for a new token or a resume, each protected mapped group for a delete, or the person that the caller ends |
| `scim.uniqueness` | 409 | The `externalId` or the `userName` exists |
| `scim.mutability` | 400 | A change of `externalId` |
| `scim.invalid-filter`, `scim.invalid-path`, `scim.invalid-value` | 400 | The input is not accepted |
| `scim.person-refused` | 403 | A person of decision 8 |
| `scim.disabled-elsewhere` | 403 | An enable, and another source disabled the person |
| `scim.protected-person` | 403 | A create for a person with protected rights, or a change of `userName` or `emails` of one, or an enable of one |
| `scim.mapping-blocked` | 403 | An add to a SCIM group with a blocked mapping |
| `scim.mapping-protected` | 409 | A mapping to a protected group without trust |
| `scim.token-maker-reach` | 409 | A mapping to a group whose reach the maker of a live token does not cover |
| `scim.last-site-administrator` | 409 | The guard of the last site administrator refuses |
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
| Spoofing | A stolen SCIM token adds its thief to a team | It cannot sign in. It can fill each mapped group with an existing person, also a protected group that trusts the provider or that has full sync. So it can make an administrator. The docs page says so, and says which groups to map. The allowlist narrows where the token works |
| Tampering | A person changes their user name at the provider to the name of an administrator | The pairing never reads `userName` |
| Repudiation | A change with no record | The audit entry is in the transaction of the change |
| Information disclosure | A token reads the persons of the installation | A list shows the users of the connection only. A create for a person that another source disabled answers `active: false`, which tells the provider that the person exists. The provider sent the subject, so it knows the person |
| Tampering | A create links the principal of an administrator, so that a stolen token can disable it | The server refuses a link to a person with protected rights |
| Elevation of privilege | A person with `server:manage-sign-in` only maps a SCIM group to a group with more rights | The mapping needs a caller whose reach covers the group, checked in the transaction |
| Elevation of privilege | A person with less reach makes a token for a connection with a mapped administrator group | The create of the token and the resume need the reach of each mapped group. A later mapping checks the maker of each live token |
| Elevation of privilege | A stolen token enables an administrator who was terminated | The enable runs the test of protected rights |
| Denial of service | A person with less reach deletes the connection, so that administrators lose their groups | The delete needs the reach of each protected mapped group |
| Denial of service | A token disables each person | Break-glass accounts and temporary administrators are out of reach. The guard of the last site administrator holds. The removal alert shows the count. The audit log names each person, and an administrator can enable them again |
| Elevation of privilege | A provider maps itself to an administrator group | Only a person with `server:manage-sign-in` writes a mapping, and a mapping to a protected group needs the trust of the group |

## Failure modes

| Step | Failure | State after |
| --- | --- | --- |
| Create a user | Two creates at once | One row. The other request answers 409 |
| `PATCH` | One operation is refused | No change |
| Termination | The audit write fails | 500 and no change. The provider sends the request again |
| Termination | Maintenance mode is on | The termination does all its steps and is in the journal. Other writes answer 503 |
| Create for a person with protected rights | A person leaves and the provider has no user | The person keeps the access. The refused create sent a critical notification, and the connection lists the person |
| Termination | The guard of the last site administrator refuses | 409. The termination is stored as not applied, a critical notification goes out, and the person keeps the access |
| Termination | The person made the only live token | The termination completes. Then the token ends, and an alert says that the sync stopped |
| Termination and sign-in at once | The sign-in read the person before the termination | The start of the session checks the disabled state in the store, and is refused |
| Removal alert | The write of the alert fails after the commit | The removal stays. The next removal tries the alert again |
| Restore that replaces the access tables | The live disable records cannot be read | Abort the swap and keep access closed until the comparison succeeds |
| Mapping of a large group | The server stops | The durable operation continues. The mapping shows `applying` |

## Risks

- A provider that sends another value as `externalId` than its sign-in subject makes a second principal for each person. A termination then disables the wrong record, and the real person keeps the access. The numbers of decision 5 show it, and the docs page asks for the check before the switch-on.
- The recorded requests of the providers can change. The e2e fixtures name the date of the record.

## Release conditions of ADR 491

Require tested independent recovery accounts and a separate immediate disable path before enrollment. Forbid conversion of linked accounts to recovery principals. For a legacy conflict, alert and stop automated recovery-account writes. Remove ordinary access independently and rotate credentials the leaver knew.

Persist every unapplied event with its assigned responder, connection, principal, effective access, elapsed time, retries and resolution. Page at once. Escalate unanswered incidents to another responder with a 15-minute acknowledgement target. Deduplication of provider repeats under decision 19 never suppresses escalation. Acknowledgement does not extend access. Protect pending state from deletion of a connection. Require sufficient reach and fresh authentication when configured. Independent disable reasons continue to apply. Check service token revocation under ADR 388.
