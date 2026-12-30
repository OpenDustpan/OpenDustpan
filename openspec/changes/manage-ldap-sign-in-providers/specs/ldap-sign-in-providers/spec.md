## ADDED Requirements

### Requirement: Manage stored providers

The server SHALL accept the mode `ldap` for a stored provider on the create, read, change and delete routes of `/api/server/sign-in-providers`.

#### Scenario: Create
- **WHEN** a site administrator sends a POST to `/api/server/sign-in-providers` with the mode `ldap`
- **THEN** the server stores it and lists the effective values beside the providers of the other modes

#### Scenario: Reserved ID
- **WHEN** the ID equals the static provider ID
- **THEN** the server refuses the create with 409, names the ID and says that it comes from the configuration of the server

#### Scenario: Duplicate URL
- **WHEN** two requests race on the same directory URL
- **THEN** one answers 409 and the database holds one record

### Requirement: Fix the directory URL

If a PATCH changes the directory URL of a stored provider, then the server SHALL refuse the change with 409.

#### Scenario: URL change
- **WHEN** a PATCH names another URL
- **THEN** the server answers 409, names the rebind route and keeps the record

### Requirement: Fix the subject attribute

If a PATCH changes the subject attribute of a stored provider, then the server SHALL refuse the change with 409. If the static provider ID names another subject attribute than the recorded one, then the server SHALL refuse to start. Each person would get a new subject, and the old principal would lose its owner.

#### Scenario: PATCH of the subject attribute
- **WHEN** a PATCH changes `entryUUID` to `objectGUID`
- **THEN** the server answers 409 and keeps the record

#### Scenario: Static provider with another subject attribute
- **WHEN** the server recorded `entryUUID` for the static provider ID and starts with `--ldap-subject objectGUID`
- **THEN** the server refuses to start and names both values

### Requirement: Alert on a provider change

When a create, a change, a disable, a delete or a rebind of an LDAP provider succeeds, the server SHALL raise an alert that names the caller and the provider.

#### Scenario: Rebind raises an alert
- **WHEN** a rebind succeeds
- **THEN** the server stores one alert in the transaction of the rebind

#### Scenario: Change raises an alert
- **WHEN** a PATCH of the user filter succeeds
- **THEN** the server stores one alert in the transaction of the change

### Requirement: Delete or disable a provider

While a principal has a subject of a stored LDAP provider, the server SHALL refuse the delete of the provider with 409, and the error SHALL name the number of the principals and the disable. When a site administrator disables a stored LDAP provider, the server SHALL end the sessions of the provider.

#### Scenario: Delete with principals
- **WHEN** a site administrator deletes a provider and a principal has a subject of it
- **THEN** the server answers 409, says how many principals remain and to disable the provider, and changes nothing

#### Scenario: Delete without principals
- **WHEN** a site administrator deletes a provider and no principal has a subject of it
- **THEN** the server answers 204 and the provider is gone

#### Scenario: Deleted ID with another URL
- **WHEN** a create names the ID of a deleted provider and another directory URL
- **THEN** the server answers 409 and stores nothing

#### Scenario: Disable
- **WHEN** a site administrator disables a provider
- **THEN** its sessions end and the next sign-in through it is refused

### Requirement: Take private ranges from the operator

The server SHALL take the private address ranges that a stored LDAP provider may reach only from a start flag of the operator, and SHALL show them in the answer of the provider. A refusal of a private address to a site administrator SHALL name the start flag.

#### Scenario: Range in a request
- **WHEN** a create or a PATCH names a private range
- **THEN** the server answers 400 and stores nothing

#### Scenario: Range of the operator
- **WHEN** the operator sets a private range at the start and a site administrator reads a stored LDAP provider
- **THEN** the answer shows the range and that it comes from the start flag

#### Scenario: Private address in a create
- **WHEN** a create or a rebind names a URL with a private address that no range of the operator holds
- **THEN** the server answers 400, names the start flag and stores nothing

#### Scenario: Private directory without a range
- **WHEN** the directory of a stored provider resolves to a private address that no range of the operator holds
- **THEN** the sign-in is refused, no bind is sent, the audit entry names the start flag and the answer to the person does not

### Requirement: Reference the bind password

The server SHALL accept the bind password reference of a provider only when it names an environment variable or a file from the allowlist of the operator. The server SHALL read and clear each allowlisted variable at the start, and SHALL read an allowlisted file at each sign-in.

#### Scenario: Never returned
- **WHEN** a site administrator reads a provider
- **THEN** the answer shows the reference and no password

#### Scenario: Outside allowlist
- **WHEN** a create names a variable that is not on the allowlist
- **THEN** the server answers 400 and stores nothing

#### Scenario: Variable cleared
- **WHEN** the server has started with an allowlisted variable
- **THEN** the variable is not in the environment of the process and a sign-in uses the value that it had

#### Scenario: New password in the file
- **WHEN** the operator writes a new password to an allowlisted file while the server runs
- **THEN** the next sign-in uses the new password

#### Scenario: Unreadable value
- **WHEN** the variable was empty at the start or the file is missing at the sign-in
- **THEN** the sign-in is refused

#### Scenario: Symlink
- **WHEN** the file path leaves the allowed root through a symlink
- **THEN** the server refuses to read it

### Requirement: Refuse plain connections

If a provider uses a plain connection to a non-loopback address while the plain-connection setting is off, then the server SHALL refuse the connection.

#### Scenario: Plain refused
- **WHEN** a create names an ldap:// URL to a non-loopback host
- **THEN** the server answers 400 with the address and the setting name

#### Scenario: Setting not valid
- **WHEN** the plain-connection setting is missing or not valid
- **THEN** the server treats it as off and refuses the plain URL

#### Scenario: Setting turned off
- **WHEN** the setting changes to off after a plain provider exists
- **THEN** the next sign-in through that provider is refused and the record stays

#### Scenario: Static provider
- **WHEN** the static provider uses a plain URL while the setting is off
- **THEN** the sign-in is refused

### Requirement: Refuse a loopback directory

If the URL of a stored LDAP provider names a loopback address, then the server SHALL refuse the create with 400, and SHALL refuse each connection to a loopback address.

#### Scenario: Loopback URL
- **WHEN** a create names an ldap:// or an ldaps:// URL to a loopback address
- **THEN** the server answers 400 with the address and stores nothing

#### Scenario: Name that resolves to loopback
- **WHEN** the host name of a stored provider resolves to a loopback address at the sign-in
- **THEN** the sign-in is refused and no bind is sent

### Requirement: Keep certificate checks

If the certificate of the directory fails the check, then the server SHALL refuse the sign-in.

#### Scenario: Bad certificate
- **WHEN** the directory certificate is not signed by the CA bundle
- **THEN** the sign-in is refused

#### Scenario: StartTLS
- **WHEN** a provider uses StartTLS and the upgrade fails
- **THEN** the sign-in is refused

#### Scenario: Unreachable
- **WHEN** the directory does not answer in 10 seconds
- **THEN** the sign-in is refused

### Requirement: Restrict subject source

The server SHALL accept only `entryUUID` or `objectGUID` as the subject attribute of a static or a stored LDAP provider, and the error SHALL name the two accepted values.

#### Scenario: Mail refused
- **WHEN** a create names the mail attribute as subject
- **THEN** the server answers 400 and names `entryUUID` and `objectGUID`

#### Scenario: Other stable attribute refused
- **WHEN** a create names `nsUniqueId` or `ipaUniqueID` as subject
- **THEN** the server answers 400 and names `entryUUID` and `objectGUID`

#### Scenario: Static provider
- **WHEN** `--ldap-subject` names another attribute
- **THEN** the server refuses to start and names `entryUUID` and `objectGUID`

### Requirement: Bound user name

If the user name is empty, longer than 256 bytes or holds a control character, then the server SHALL refuse the sign-in before any bind.

#### Scenario: Control character
- **WHEN** the user name holds a control character
- **THEN** the sign-in is refused before any connection

### Requirement: Refuse unsafe sign-in

If the directory reports the user disabled, the bind fails or the user is absent, then the server SHALL refuse the sign-in.

#### Scenario: Disabled user
- **WHEN** the directory reports the user disabled
- **THEN** the sign-in is refused and an audit entry is written

#### Scenario: Empty password
- **WHEN** the password is empty
- **THEN** the sign-in is refused before any bind

#### Scenario: Referral
- **WHEN** the directory answers with a referral only
- **THEN** the sign-in is refused and no referral is followed

#### Scenario: Absent user
- **WHEN** the directory has no entry for the user
- **THEN** the sign-in is refused and no membership changes

### Requirement: Limit directory answers

If a group search returns more than 1000 entries, then the server SHALL refuse the sign-in.

#### Scenario: Oversize answer
- **WHEN** the group search returns 1001 entries
- **THEN** the sign-in is refused with no partial result

### Requirement: Apply LDAP groups

When an LDAP sign-in through a static or a stored provider returns groups, the server SHALL apply them through the one membership function with source ldap under the protected-group rules.

#### Scenario: Applied
- **WHEN** an LDAP sign-in returns group memberships, nested groups included
- **THEN** the mapped memberships change as a flat list with source ldap and each change has an audit entry

#### Scenario: Protected
- **WHEN** a claim names a protected group
- **THEN** the server skips the add and writes an audit entry

### Requirement: Count removals

When an LDAP sign-in removes group memberships, the server SHALL count the removals for the mass removal alert with the source kind `identity-provider` and the provider ID. The removal log keeps two kinds, `identity-provider` and `scim-token`, and an LDAP directory is an identity provider (change ldap-groups-use-the-ldap-source).

#### Scenario: Removal counted
- **WHEN** a sign-in removes three memberships
- **THEN** the count rises by three with the source kind `identity-provider` and the provider ID

### Requirement: Bind static directory

If the static LDAP provider ID points at another directory URL than the recorded one, then the server SHALL refuse to start.

#### Scenario: Changed URL
- **WHEN** the URL differs from the record
- **THEN** the server refuses to start and names the ID, the old URL, the new URL and the procedure: start without the LDAP flags or with the old URL, call the rebind route, start with the new URL

#### Scenario: Same URL
- **WHEN** the URL equals the record
- **THEN** the server starts

#### Scenario: First start
- **WHEN** no row exists and no principal has a subject of the provider ID
- **THEN** the server writes the row and starts

#### Scenario: Concurrent first start
- **WHEN** two servers start together with no row
- **THEN** one row exists and the other server reads it

#### Scenario: Lost record
- **WHEN** the row is missing and a principal with a subject that starts with the prefix of the provider ID came from a sign-in or signed in before
- **THEN** the server refuses to start and names the procedure: start without the LDAP flags, call the rebind route, start with the LDAP flags

#### Scenario: Lost record that a rebind cannot restore
- **WHEN** the row is missing, a principal of the provider ID signed in before, and none came from an LDAP sign-in or one came from another kind of provider
- **THEN** the server refuses to start and names a restore of a backup or a new provider ID, and no rebind

#### Scenario: Other kind of provider takes the ID
- **WHEN** the row is missing, a principal of the provider ID came from a sign-in or signed in before, and an OpenID Connect or OAuth 2.0 provider is created or started with the ID
- **THEN** the server refuses it with 409 or refuses to start, and writes no row

#### Scenario: Person made before the first start
- **WHEN** the row is missing and each principal of the provider ID was made by an administrator and never signed in
- **THEN** the server records the URL and starts

### Requirement: Check the record at a sign-in

When a provider of the configuration completes a sign-in or reports a person as disabled, the server SHALL write a missing record of the provider or compare the record, before it reaches a person. A restore can remove or replace the record while the server runs.

#### Scenario: Restore of a backup from before the provider
- **WHEN** a restore removed the record, no person of the provider signed in before, and a person then signs in
- **THEN** the server writes the record, the person signs in, and the next start succeeds

#### Scenario: Restore of a record with another issuer or URL
- **WHEN** a restore replaced the record with another issuer or directory URL and a person then signs in
- **THEN** the server refuses the sign-in with an audit entry, and makes, finds and disables no person

#### Scenario: Record not readable
- **WHEN** the server cannot read or write the record
- **THEN** the sign-in stops, and no session starts

### Requirement: Authorize rebind

If a caller lacks the action `server:manage-sign-in`, or has no fresh authentication while the setting `freshAuthEnabled` is on, then the server SHALL refuse the rebind route.

#### Scenario: No action
- **WHEN** a caller without the action calls the rebind route
- **THEN** the server answers 403 and changes no record

#### Scenario: No fresh authentication
- **WHEN** `freshAuthEnabled` is on and a caller with the action has no fresh authentication
- **THEN** the server answers 403 and changes no record

#### Scenario: Setting off
- **WHEN** `freshAuthEnabled` is off and a caller with the action calls the rebind route with a reason
- **THEN** the server asks for no fresh authentication

### Requirement: Rebind needs the reach of the people

If the reach of the caller does not cover the reach of each principal of the provider ID, of each group of such a principal and of each group that the provider maps, then the server SHALL refuse the rebind in the transaction of the change.

#### Scenario: Person outside the reach
- **WHEN** a caller with the action calls the rebind route and a principal of the provider holds an action that the caller does not hold
- **THEN** the server answers 403, changes no record, ends no session and writes an audit entry with the outcome `denied`

#### Scenario: Disabled person outside the reach
- **WHEN** a disabled principal of the provider holds an action that the caller does not hold
- **THEN** the server answers 403, because an administrator can enable the principal again after the rebind

#### Scenario: Grant during the request
- **WHEN** a principal of the provider gets a grant outside the reach of the caller after the request starts and before the write
- **THEN** the server refuses the rebind

### Requirement: Alert on rebind

When a rebind succeeds, the server SHALL send the notification `sign-in-provider.rebound` to the administrators in the transaction of the change.

#### Scenario: Alert
- **WHEN** a rebind succeeds
- **THEN** the administrators get one notification with the caller, the provider ID, the old URL and the new URL

#### Scenario: Refused rebind
- **WHEN** a rebind is refused
- **THEN** no notification is sent

### Requirement: Rebind on purpose

When a site administrator with the action `server:manage-sign-in` calls `POST /api/server/sign-in-providers/{id}/rebind` with a reason, the server SHALL change the recorded URL, end the sessions of the provider and write an audit entry.

#### Scenario: Rebind
- **WHEN** the rebind route is called with a reason and a valid URL
- **THEN** the sessions of the provider end and the next start with the new URL succeeds

#### Scenario: No reason
- **WHEN** the rebind route is called without a reason
- **THEN** the server answers 400 and changes no record

#### Scenario: Host that is not a DNS name
- **WHEN** the rebind route is called with a URL whose host is not an IP address or a DNS name in ASCII of at most 253 bytes
- **THEN** the server answers 400, changes no record and shows no part of the URL

#### Scenario: Lost record restored
- **WHEN** the server runs without the LDAP flags and the rebind route is called for an ID that has principals and no recorded URL
- **THEN** the server records the URL and the next start with that URL succeeds

#### Scenario: Provider of another mode
- **WHEN** the rebind route is called for an ID whose record or stored provider is not an LDAP provider
- **THEN** the server answers 409 and changes no record

#### Scenario: Lost record with no proof of the mode
- **WHEN** the rebind route is called for an ID that has principals, no record and no stored provider, and a principal came from another kind of provider or none came from an LDAP sign-in
- **THEN** the server answers 409, because the principals can belong to another identity provider

#### Scenario: Audit content
- **WHEN** the rebind succeeds
- **THEN** the audit entry holds the caller, the reason, the old URL and the new URL
