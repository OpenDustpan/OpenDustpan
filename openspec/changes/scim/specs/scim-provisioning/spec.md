## ADDED Requirements

### Requirement: A connection holds the right of an identity provider to write

The server SHALL make a SCIM connection, its service principal, a grant of the role `scim-provisioner` on the connection, its first token, the audit entry and the alert in one transaction. A caller SHALL need `server:manage-sign-in` and `principal:manage-tokens`, and a fresh authentication when `freshAuthEnabled` is on.

#### Scenario: New connection
- **WHEN** a site administrator makes a connection for an existing sign-in provider
- **THEN** the answer is 201 with the base URL and the token, and the grant names the administrator as its creator

#### Scenario: Failed audit entry
- **WHEN** the write of the audit entry fails
- **THEN** the answer is 500 and there is no connection, principal, grant or token

#### Scenario: Caller without the action
- **WHEN** a caller without `server:manage-sign-in` makes or changes a connection
- **THEN** the answer is 403

#### Scenario: Fresh step
- **WHEN** `freshAuthEnabled` is on and the caller has no fresh authentication
- **THEN** the answer is 403 with the code `mfa.fresh-step-required`

#### Scenario: Provider in use
- **WHEN** a person deletes a sign-in provider that a connection names
- **THEN** the answer is 409 and names the connection

#### Scenario: Second connection for a provider
- **WHEN** a person makes a connection for a provider that has one
- **THEN** the answer is 409

#### Scenario: Entra ID
- **WHEN** a person makes a connection for a provider whose issuer is Microsoft Entra ID
- **THEN** the answer is 400 and says that the provider is not supported yet

#### Scenario: Missing provider
- **WHEN** a provider of the configuration file is gone after a restart
- **THEN** each SCIM request of its connection that is not a termination answers 503, and the API and an alert name the provider

#### Scenario: Other credentials of the service principal
- **WHEN** a person makes an access token, a trust rule or another grant for the service principal of a connection, or disables or deletes it
- **THEN** the answer is 409

#### Scenario: Deleted connection
- **WHEN** a person deletes a connection
- **THEN** its tokens and its memberships end, and no person is disabled

#### Scenario: Delete by a caller with less reach
- **WHEN** a person whose reach does not cover a protected mapped group deletes the connection
- **THEN** the answer is 403 `scim.reach-too-small`, nothing changes, and the audit log has a denied entry

### Requirement: A SCIM token works on one connection only

The server SHALL accept on the SCIM routes only a live token of the kind `scim` of the connection in the path, whose principal holds the action of the route. No other route SHALL accept the kind. The IP allowlists SHALL apply.

#### Scenario: Wrong credential
- **WHEN** a request has no token, an expired token, a token of another kind or a token of another connection
- **THEN** the answer is 401 in the SCIM error form, nothing changes and the audit log has an entry

#### Scenario: Expired credential flood
- **WHEN** a client uses the same expired SCIM token 1,000 times in one minute across two servers, including a restart
- **THEN** each request gets 401 and the audit log has exactly one denied entry for that token ID and expiry value, without the token

#### Scenario: Token on another API
- **WHEN** a SCIM token calls a route outside its connection
- **THEN** the answer is 401

#### Scenario: Address that is not allowed
- **WHEN** a request with a live token comes from an address outside the allowlist
- **THEN** the server refuses it and writes an audit entry

#### Scenario: Revoked grant
- **WHEN** an administrator revoked the grant of the connection
- **THEN** the answer is 403

### Requirement: Tokens change with no gap

A connection SHALL have at most two live tokens. A token SHALL live at most 365 days. The server SHALL store its hash and SHALL show its value once.

#### Scenario: Third token
- **WHEN** a person makes a token and two live tokens exist
- **THEN** the answer is 409

#### Scenario: Life that is too long
- **WHEN** a person asks for a token of 366 days
- **THEN** the answer is 400

### Requirement: A token needs the reach of the mapped groups

The server SHALL make a token, and SHALL resume a connection, only for a caller whose reach covers the reach of each mapped group. It SHALL check this in the transaction. The revoke of a token SHALL not need this reach.

#### Scenario: Token by a caller with less reach
- **WHEN** a person with a custom role of `server:manage-sign-in` and `principal:manage-tokens` makes a token for a connection with a mapped administrator group
- **THEN** the answer is 403 `scim.reach-too-small`, there is no token, and the audit log has a denied entry

#### Scenario: Token that is older than the mapping
- **WHEN** a person with less reach made a live token, and an administrator then maps an administrator group
- **THEN** the answer is 409 `scim.token-maker-reach`, it names the token, and there is no mapping

#### Scenario: Group that gets more reach later
- **WHEN** a mapped group gets a grant that the maker of a live token does not cover
- **THEN** the connection lists the token in `tokensWithLessReach`, and an alert goes out

#### Scenario: Maker who loses the administrator role
- **WHEN** the maker of a live token loses the site administrator role, keeps an act-as path to the service principal, and the connection has a mapped administrator group
- **THEN** the next request with the token answers 401, and an alert says that the sync stopped

#### Scenario: Fast stop
- **WHEN** the same person revokes the token of that connection
- **THEN** the token ends

### Requirement: A SCIM token ends with the right of its maker

The server SHALL revoke a SCIM token when its maker loses the last act-as path to the service principal. The connection SHALL name the maker of each token. The server SHALL raise an alert when a connection loses its last live token.

#### Scenario: SCIM terminates the maker
- **WHEN** SCIM terminates the person who made the only live token
- **THEN** the person is disabled, the next SCIM request answers 401, and an alert says that the sync stopped and how to make a token

#### Scenario: Token of a second maker
- **WHEN** another administrator made the second token before that termination
- **THEN** the second token works

### Requirement: A token warns before it expires

The server SHALL warn 14 days and 3 days before the expiry of a SCIM token, with the settings of the warnings of access tokens. It SHALL send each warning once.

#### Scenario: Token that is near the end of its inactivity
- **WHEN** no request used a token, and its time of inactivity ends in 3 days
- **THEN** the server warns once

#### Scenario: Restart
- **WHEN** the server restarts after a warning
- **THEN** it does not send the same warning again

### Requirement: A user is paired by the subject of the sign-in provider

The server SHALL pair a SCIM user with the principal whose subject is the ID of the paired provider, a colon and the `externalId`. It SHALL never pair by `userName` or an email. It SHALL refuse a link to a person whose reach holds a sensitive action that is not confined to one namespace. When no such principal exists, it SHALL make a person with the source `scim`, no grant and no group.

#### Scenario: Person who signs in later
- **WHEN** SCIM makes a user, and the person signs in through the paired provider with the same subject
- **THEN** there is one principal

#### Scenario: Person who signed in before
- **WHEN** SCIM makes a user for a principal that exists
- **THEN** the user is linked to the principal, and its source, grants and groups do not change

#### Scenario: Member of a protected group
- **WHEN** SCIM makes a user for a member of a protected group, also one who signed in through the paired provider before
- **THEN** the answer is 403 `scim.protected-person`, there is no SCIM user, the principal does not change, and the audit log has a denied entry

#### Scenario: Direct grant
- **WHEN** SCIM makes a user for a person who is in no group and has a direct grant of `site-administrator`
- **THEN** the answer is 403 `scim.protected-person`

#### Scenario: Reach that cannot be read
- **WHEN** the server cannot read the reach of the person
- **THEN** the create fails, and no link exists

#### Scenario: Refused person stays visible
- **WHEN** SCIM sends the refused create three times
- **THEN** the connection lists the person once in `refusedUsers`, and the site administrators got one critical notification

#### Scenario: Protected rights after the link
- **WHEN** a linked person gets protected rights and SCIM then terminates the person
- **THEN** the connection listed the person in `protectedUsers`, and the person is disabled at once

#### Scenario: Principal that a person made again
- **WHEN** an administrator deleted the principal of a SCIM user and made one with the same subject and protected rights
- **THEN** the next SCIM write of the user answers 403 `scim.protected-person`

#### Scenario: Right of a new connection
- **WHEN** a site administrator makes a connection
- **THEN** the answer and the alert say that the provider can disable each person that it links

#### Scenario: Create of an inactive user
- **WHEN** SCIM makes a user with `active: false`
- **THEN** the person is disabled from the start

#### Scenario: Deleted principal
- **WHEN** an administrator deleted the principal of an inactive SCIM user, and the person signs in
- **THEN** the sign-in is refused and makes no principal

#### Scenario: Administrator brings a person back
- **WHEN** SCIM terminated a person and an administrator enables the principal, or makes the principal again after a delete
- **THEN** the person can sign in

#### Scenario: Numbers of the pairing
- **WHEN** a connection has 3 users and 1 of them signed in through the provider
- **THEN** the connection shows 3 users, 1 with a sign-in and 2 without

#### Scenario: User name of an administrator
- **WHEN** SCIM makes a user with the `userName` of an administrator and another `externalId`
- **THEN** the server makes another person, and the administrator does not change

#### Scenario: Repeated user
- **WHEN** a create repeats an `externalId` or a `userName` of the connection
- **THEN** the answer is 409 `uniqueness`

#### Scenario: Changed external ID
- **WHEN** a request changes the `externalId` of a user
- **THEN** the answer is 400 `mutability`

#### Scenario: PUT with no external ID
- **WHEN** a `PUT` has no `externalId` and has `active: false`
- **THEN** the stored `externalId` stays, and the person is disabled

### Requirement: SCIM writes only to ordinary persons

The server SHALL refuse a SCIM write to a principal that is not a person, a break-glass account, a temporary administrator, a dev person, a local user or a reserved subject. It SHALL refuse a change of `userName` or `emails` of a person with protected rights. Each refusal SHALL have an audit entry.

#### Scenario: Break-glass account
- **WHEN** SCIM deactivates a break-glass account, also when another one works
- **THEN** the answer is 403 and the account does not change

#### Scenario: Linked person who became a break-glass account
- **WHEN** SCIM terminates a linked person who is a break-glass account or a temporary administrator now
- **THEN** the answer is 403, `unappliedTerminations` lists the person, and one critical notification exists

#### Scenario: Attribute of a protected member
- **WHEN** SCIM changes the `userName` of a member of a protected group
- **THEN** the answer is 403 and the user does not change

#### Scenario: Refused attribute with a termination
- **WHEN** a `PUT` for a protected person has a new `userName` and `active: false`
- **THEN** the person is disabled, the `userName` does not change, and the audit entry names it

### Requirement: A termination applies at once

On `active: false` or `DELETE`, the server SHALL disable the person, end the console sessions, end the memberships of the connection and write the audit entry in one transaction. The server SHALL refuse a SCIM change that the guard of the last site administrator refuses. The guard SHALL refuse a change that leaves no site administrator when one existed before, and a change after which no lasting one who can sign in exists when one existed before. It SHALL keep the access tokens, and they SHALL not work. No count of terminations SHALL refuse one.

#### Scenario: Next command
- **WHEN** SCIM terminates a person
- **THEN** the next CLI command with a token of the person gets 401

#### Scenario: Many terminations
- **WHEN** SCIM terminates 200 persons and sends each request that got 429 again
- **THEN** all 200 are disabled

#### Scenario: Many terminations with no mapping
- **WHEN** SCIM terminates 10 persons in 15 minutes and the connection has no mapping
- **THEN** the server raises the removal alert

#### Scenario: One termination with no mapping
- **WHEN** SCIM terminates 1 person and the connection has no mapping
- **THEN** there is no removal alert

#### Scenario: One termination counts once
- **WHEN** SCIM terminates 5 persons who are in one mapped group of 100 members
- **THEN** the count of the connection is 5

#### Scenario: Last site administrator
- **WHEN** SCIM terminates the last lasting site administrator
- **THEN** the answer is 409, the person stays enabled, `unappliedTerminations` lists the person, and a denied audit entry and one critical notification exist

#### Scenario: No lasting administrator before the change
- **WHEN** each site administrator is temporary, and SCIM terminates a person who is no administrator
- **THEN** the person is disabled at once, and an alert says that no lasting site administrator exists

#### Scenario: Repeated refused termination
- **WHEN** SCIM sends the refused termination 100 times in one hour
- **THEN** there is one critical notification, and the audit log shows the repeats

#### Scenario: Dismissed termination
- **WHEN** an independent administrator with sufficient reach dismisses a proven false match with a reason and evidence
- **THEN** the person keeps the access, a critical notification names the administrator, the person and the reason, and the connection can be deleted

#### Scenario: Dismiss of the own termination
- **WHEN** an administrator dismisses the own termination
- **THEN** the answer is 403, and the audit log has a denied entry

#### Scenario: Termination after a dismiss
- **WHEN** SCIM sends the termination again one hour after the dismiss
- **THEN** a new critical notification exists

#### Scenario: Only a break-glass account with no passkey remains
- **WHEN** SCIM terminates a site administrator, and the only other one is a break-glass account that cannot sign in
- **THEN** the answer is 409

#### Scenario: Only a temporary administrator remains
- **WHEN** SCIM terminates a site administrator, and the only other one is a temporary administrator
- **THEN** the answer is 409

#### Scenario: Last administrator through a mapped group
- **WHEN** a request removes the last lasting site administrator from a SCIM group, or a person deletes that mapping
- **THEN** the answer is 409, and nothing changes

#### Scenario: Stored termination applied later
- **WHEN** another lasting site administrator exists, and an administrator applies the stored termination
- **THEN** the person is disabled, and `unappliedTerminations` is empty

#### Scenario: Missing provider and a termination
- **WHEN** the provider of the connection is gone after a restart, and SCIM terminates a person
- **THEN** the person is disabled at once

#### Scenario: Mass termination and break-glass
- **WHEN** SCIM sends a termination for each person of the installation, break-glass accounts included
- **THEN** each break-glass account stays enabled, and the removal alert fires.

#### Scenario: Break-glass member with the source of a connection
- **WHEN** a stored membership of a break-glass account has the source of a connection, and the connection is deleted
- **THEN** the membership stays, and the audit log has an entry

#### Scenario: Sign-in at the same time
- **WHEN** a person signs in while SCIM terminates the person
- **THEN** no session of the person works after the termination

#### Scenario: Maintenance mode
- **WHEN** SCIM terminates a person in maintenance mode
- **THEN** the person is disabled, the memberships of the connection end, and the journal has the termination and the connection

#### Scenario: Restore after a termination in maintenance mode
- **WHEN** a restore of an older backup applies the journal
- **THEN** the person is disabled by the connection, the SCIM user is inactive, and the connection can enable the person later

#### Scenario: Restore that replaces the access tables
- **WHEN** a restore replaces the access tables
- **THEN** each SCIM token is revoked, each connection is suspended, no SCIM request changes anything, and an alert asks a person to act

#### Scenario: Person that SCIM disabled after the backup
- **WHEN** a restore replaces the access tables, and SCIM disabled a person after the backup
- **THEN** the disable stays effective and any ambiguous stable identity stays in quarantine

#### Scenario: Restore that would disable the only administrator
- **WHEN** the backup has one site administrator, and SCIM disabled this person after the backup
- **THEN** the known disable remains effective and the operator uses the independent recovery procedure

#### Scenario: Person that the backup has and the connection does not
- **WHEN** a check refuses the disable of a person after a restore, and the backup has no SCIM user of the person
- **THEN** the person remains unable to sign in, the result lists the person and a critical notification names the person

#### Scenario: Person who keeps the own user
- **WHEN** a person chooses `keep` for the own user after a restore, or removes the own entry of `refusedUsers`
- **THEN** the answer is 403, nothing changes, and the audit log has a denied entry

#### Scenario: Read after a restore
- **WHEN** the provider only reads a user of a connection in the state `reconciling`
- **THEN** the user stays in the list

#### Scenario: Resume after a restore
- **WHEN** an administrator resumes the connection and starts a full provisioning
- **THEN** the connection lists each active user that no request named since the restore, and quarantines uncertain access until full reconciliation or independent evidence resolves it

#### Scenario: Deleted user
- **WHEN** SCIM reads a user after its `DELETE`
- **THEN** the answer is 404, and the audit log still names the person

### Requirement: Revocation of the tokens is opt-in

The setting `identity.revokeTokensOnRemoval` SHALL be off by default, and the API SHALL show its effective value. When it is on, a termination SHALL revoke the access tokens in the same transaction, with an audit entry for each.

#### Scenario: Setting on
- **WHEN** the setting is on and SCIM terminates a person
- **THEN** the tokens are revoked, and an enable does not bring them back

### Requirement: Only the connection that disabled a person enables the person

The server SHALL store who disabled a person, with one record for each source. On `active: true`, it SHALL enable the person and remove the record of the connection only when no other record, unresolved termination or quarantine blocks the enable. Else it SHALL change nothing. An enable SHALL apply the SCIM groups of the person again.

#### Scenario: Return of a person
- **WHEN** a connection disabled a person and sends `active: true`
- **THEN** the person is enabled, and joins the mapped groups that the provider still names

#### Scenario: Return of a person with protected rights
- **WHEN** a person got a grant of `site-administrator` after the link, SCIM terminated the person, and SCIM sends `active: true`
- **THEN** the answer is 403 `scim.protected-person`, the person stays disabled, and a denied audit entry and one notification exist

#### Scenario: Update of a person that an administrator enabled
- **WHEN** an administrator enabled a person with protected rights after a termination, and SCIM sends `active: true`
- **THEN** the SCIM user is active, and the request works

#### Scenario: Repeated termination after an enable by an administrator
- **WHEN** an administrator enabled the person, and the provider sends `active: false` again
- **THEN** the person is disabled by the connection

#### Scenario: No value for active
- **WHEN** a `PUT` for a terminated person has no `active`, or a `PATCH` removes `active`
- **THEN** the person stays disabled

#### Scenario: Create for a person that the connection disabled
- **WHEN** SCIM deletes a user and makes it again with `active: true`
- **THEN** the person is enabled

#### Scenario: Create that ends an existing person
- **WHEN** SCIM makes a user with `active: false` for a principal that exists
- **THEN** each step and each guard of a termination applies

#### Scenario: Return with a blocked mapping
- **WHEN** one of those groups has a blocked mapping
- **THEN** the person is enabled and does not join that group, and an audit entry and an alert name the group

#### Scenario: Disable with no known source
- **WHEN** a stored principal has a time of the disable and no record of a source
- **THEN** the answer to `active: true` is 403

#### Scenario: Disabled by an administrator
- **WHEN** an administrator disabled the person, before or after a termination
- **THEN** the answer to `active: true` is 403, the person stays disabled and the audit log has an entry

### Requirement: A SCIM group gives rights only through a mapping

The server SHALL store a SCIM group with an ID of its own. No grant SHALL name it. A stored mapping SHALL name the connection, that ID and a group. The rules of protected groups, closed groups, trust, full sync, suspension and pins SHALL be the same as for a group claim at a sign-in.

#### Scenario: Group with the name of an administrator group
- **WHEN** SCIM makes a group whose `displayName` is the name of a group that exists
- **THEN** its members get no right

#### Scenario: Renamed group
- **WHEN** SCIM changes the `displayName` of a mapped group
- **THEN** the mapping and the memberships stay

#### Scenario: New mapping
- **WHEN** a person maps a SCIM group that has at most 1000 members
- **THEN** the members join the group in the transaction of the change

#### Scenario: New mapping of a large SCIM group
- **WHEN** a person maps a SCIM group that has 1001 members
- **THEN** the mapping shows `applying` with the number of persons left, and then `applied`, also after a restart

#### Scenario: Protected group
- **WHEN** SCIM adds a member to a SCIM group that maps to a protected group without trust
- **THEN** the answer is 403 in the SCIM error form, nothing changes, and the audit entry and an alert name the group and the mapping

#### Scenario: Mapping by a caller with less reach
- **WHEN** a person who holds only `server:manage-sign-in` maps a SCIM group to a group whose reach is larger
- **THEN** the answer is 403 `scim.reach-too-small`, there is no mapping, and the audit log has a denied entry

#### Scenario: Group that gets rights during the request
- **WHEN** the group gets a grant between the check of the service and the write of the mapping
- **THEN** the check in the transaction refuses the mapping

#### Scenario: Disabled member
- **WHEN** SCIM adds a disabled person and an enabled person to a SCIM group in one request
- **THEN** the request works, the enabled person joins the mapped group, and the disabled person joins it after an enable

#### Scenario: New name from Okta
- **WHEN** a `PATCH` of a group holds the `id` of the group and a new `displayName`
- **THEN** the name changes. With another `id`, the answer is 400 `mutability`

#### Scenario: Mapping to a protected group
- **WHEN** a person maps a SCIM group to a protected group without trust
- **THEN** the answer is 409, and there is no mapping

#### Scenario: Group that becomes protected later
- **WHEN** a mapped group becomes protected
- **THEN** the mapping shows `blocked`, and an alert names the group and the mapping

#### Scenario: Add and removal in one request
- **WHEN** a request adds one member and removes another in a SCIM group with a blocked mapping
- **THEN** the answer is 403, nothing changes, and the alert names the removal that did not happen

#### Scenario: Only removals with a blocked mapping
- **WHEN** a request only removes members of a SCIM group with a blocked mapping
- **THEN** the request works

#### Scenario: Termination with a blocked mapping
- **WHEN** SCIM terminates a member of a SCIM group with a blocked mapping
- **THEN** the person is disabled at once

#### Scenario: Member with less reach than the group
- **WHEN** SCIM adds a member whose reach does not cover the delegation of the mapped group
- **THEN** the person does not join the group, and the audit entry names the rule

#### Scenario: Last mapping
- **WHEN** a person deletes the last mapping of a connection
- **THEN** the memberships that it gave end

#### Scenario: Deleted SCIM group
- **WHEN** SCIM deletes a mapped SCIM group
- **THEN** the mapping ends with the memberships that only it gave, a membership in a protected group is suspended, and an alert names the group

#### Scenario: PUT with no members
- **WHEN** a `PUT` of a SCIM group has no `members`
- **THEN** its members stay

#### Scenario: Member of another connection
- **WHEN** SCIM adds a user ID of another connection to a SCIM group
- **THEN** the answer is 400 `invalidValue`, and nothing changes

#### Scenario: Removal from a protected group
- **WHEN** SCIM removes a member from a SCIM group that maps to a protected group
- **THEN** the membership loses its rights at once and is suspended

#### Scenario: Many removals
- **WHEN** the removals of one connection reach the limit of the removal alert
- **THEN** the server raises the alert and applies each removal

### Requirement: A PATCH is atomic

The server SHALL apply all operations of a `PATCH`, or none.

#### Scenario: One refused operation
- **WHEN** one operation of a `PATCH` is refused
- **THEN** the answer is the SCIM error of that operation and nothing changes

### Requirement: The server accepts a small part of SCIM

The server SHALL accept filters of `eq` on `userName`, `externalId` and `displayName`, joined with `and`. It SHALL ignore each attribute of the core and enterprise schemas that it does not keep, and SHALL never store, log or audit its value. It SHALL refuse an attribute of no known schema. It SHALL accept operation names in any case and `active` as a boolean or as the text of one. `/ServiceProviderConfig` SHALL say what is not supported.

#### Scenario: Hostile filter
- **WHEN** a filter holds a quote inside a value, a line feed, `or` or another operator
- **THEN** the answer is 400 `invalidFilter`, and no query runs with the text

#### Scenario: Unknown attribute
- **WHEN** a body holds an attribute of no known schema
- **THEN** the answer is 400 `invalidValue` and names the attribute

#### Scenario: Two keys that differ in case
- **WHEN** a body holds `active: true` and `Active: false`
- **THEN** the answer is 400 `invalidValue`, and nothing changes

#### Scenario: Password in a create
- **WHEN** a create holds `password` and `locale`
- **THEN** the server makes the user, and no row, log line, audit entry or answer holds either value

#### Scenario: Removal of named members
- **WHEN** a `PATCH` has a `remove` of `members` with an array of one member
- **THEN** only that member leaves the SCIM group

#### Scenario: Code of an error
- **WHEN** a SCIM route answers an error
- **THEN** the body has the members of RFC 7644 and also `errorCode`

#### Scenario: Text for active
- **WHEN** a `PATCH` sets `active` to the text `"False"`
- **THEN** the server terminates the person

#### Scenario: Limits
- **WHEN** a body is larger than 1 MiB, or one request has more than 1000 members
- **THEN** the answer is 413, and nothing changes

### Requirement: Each SCIM change has a record

The server SHALL write an audit entry in the transaction of each SCIM change. The entry SHALL name the service principal of the connection, the token ID, the object and the change. It SHALL not hold the token.

#### Scenario: Audit export
- **WHEN** SCIM makes, changes and terminates a person
- **THEN** the audit export lists each change with its actor and time

### Requirement: SCIM must preserve and resolve each unapplied termination

The installation SHALL require independent recovery access before enabling provisioning. It SHALL retain each unapplied termination, page the responsible administrator and escalate unanswered incidents separately from duplicate notifications. It SHALL prevent linked identities from becoming recovery accounts.

#### Scenario: Another lasting administrator becomes available
- **WHEN** a pending last-administrator termination no longer violates the guard
- **THEN** the server automatically retries it and audits the result

#### Scenario: The restore cannot compare live revocations
- **WHEN** the required live read fails
- **THEN** the swap stops and no revoked authority returns

#### Scenario: The connection missed a termination
- **WHEN** the connection resumes after a restore without reliable evidence for a user
- **THEN** that user's uncertain access remains unavailable until full reconciliation or an independent decision with evidence
