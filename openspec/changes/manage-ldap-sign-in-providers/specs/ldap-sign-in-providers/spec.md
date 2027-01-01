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
- **THEN** one answers 409 and the database holds one provider and one record

#### Scenario: Static provider at the directory of a stored provider
- **WHEN** the server starts with a static provider at the directory URL of a stored provider that has another ID
- **THEN** the server refuses to start and names both IDs

#### Scenario: Stored provider at the directory of another ID with people
- **WHEN** a create or a rebind names the directory URL of the record of another ID that has people and no stored provider
- **THEN** the server answers 409, names both IDs and stores nothing

### Requirement: Fix the directory URL

If a PATCH changes the directory URL of a stored provider, then the server SHALL refuse the change with 409.

#### Scenario: URL change
- **WHEN** a PATCH names another URL
- **THEN** the server answers 409, names the rebind route and keeps the record

### Requirement: Compare a stored provider at each sign-in

The server SHALL compare the version, the directory URL and the subject attribute that a sign-in used with the stored provider and its record, before it finds, makes or disables a person, again in the transaction that changes the memberships of the person, and again in the transaction that creates the session. If one differs, or the record is lost, then the server SHALL refuse the sign-in.

#### Scenario: Rebind before the bind
- **WHEN** a rebind commits after a sign-in read the provider, and the old directory accepts the password
- **THEN** the sign-in is refused, no person is made or disabled, and the audit entry has the reason

#### Scenario: Rebind before the memberships
- **WHEN** a rebind commits after the sign-in found the person and before it changes the memberships
- **THEN** the transaction of the memberships refuses the sign-in, no membership changes, no session exists, and the audit entry has the reason

#### Scenario: Rebind before the session
- **WHEN** a rebind commits after the sign-in found the person and before it creates the session
- **THEN** the transaction of the session refuses it and no session exists

#### Scenario: Lost or different record
- **WHEN** the record of a stored provider is gone, or names another URL or subject attribute
- **THEN** each sign-in through the provider is refused

### Requirement: Fix the subject attribute

If a PATCH changes the subject attribute of a stored provider, then the server SHALL refuse the change with 409. If the static provider ID names another subject attribute than the recorded one, then the server SHALL refuse to start. Each person would get a new subject, and the old principal would lose its owner.

#### Scenario: PATCH of the subject attribute
- **WHEN** a PATCH changes `entryUUID` to `objectGUID`
- **THEN** the server answers 409 and keeps the record

#### Scenario: Static provider with another subject attribute
- **WHEN** the server recorded `entryUUID` for the static provider ID and starts with `--ldap-subject objectGUID`
- **THEN** the server refuses to start and names both values

#### Scenario: Rebind with another subject attribute
- **WHEN** a rebind of a provider with the recorded attribute `entryUUID` names `objectGUID`
- **THEN** the server answers 409, and the record and the sessions stay

#### Scenario: Rebind of a stored provider with a lost record
- **WHEN** the record of a stored provider is lost and the rebind names another subject attribute than the stored provider has
- **THEN** the server answers 409 and writes nothing, and a rebind with no attribute takes the one of the stored provider

#### Scenario: Rebind of a lost record with no subject attribute
- **WHEN** the record of a provider with no stored settings is lost and the rebind names no subject attribute
- **THEN** the server answers 400 and names the two accepted values

### Requirement: Alert on a provider change

When a create, a change, a disable, a delete or a rebind of an LDAP provider succeeds, the server SHALL raise an alert that names the caller and the provider. A rebind sends `sign-in-provider.rebound`, and each other change sends `sign-in-provider.changed` with the names of the changed settings and no value.

#### Scenario: Rebind raises an alert
- **WHEN** a rebind succeeds
- **THEN** the server stores one alert in the transaction of the rebind

#### Scenario: Change raises an alert
- **WHEN** a PATCH of the user filter succeeds
- **THEN** the server stores one alert in the transaction of the change

#### Scenario: Refused change
- **WHEN** the store refuses a create, a change, a disable or a delete
- **THEN** the server stores no alert

#### Scenario: Disable in maintenance mode
- **WHEN** an administrator disables an LDAP provider in maintenance mode
- **THEN** the server stores the alert in the transaction of the disable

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

### Requirement: Contain settings that the server cannot read

If the server cannot read the settings of a stored LDAP provider, then the server SHALL show this provider with `settingsRefused` and no settings, SHALL keep the other providers, SHALL sign nobody in through it and SHALL accept its disable and its delete. Such a provider SHALL NOT count as a sign-in path, and SHALL NOT turn on the password sign-in or make a password count as a fresh step.

#### Scenario: List with a damaged provider
- **WHEN** the settings of one stored provider cannot be read and a site administrator lists the providers
- **THEN** the answer is 200, has each provider and marks only the damaged one

#### Scenario: Sign-in through a damaged provider
- **WHEN** a person signs in through a provider whose settings cannot be read
- **THEN** the server answers 503 `sign-in.unavailable` with a text that names no cause, sends no bind and writes a refused audit entry with the cause, with a limit for each source address and each cause

#### Scenario: Disable of a damaged provider
- **WHEN** a site administrator disables a provider whose settings cannot be read, and another sign-in path stays
- **THEN** the server answers 200 and ends its sessions

#### Scenario: Last good provider
- **WHEN** the password sign-in is off and a site administrator disables the last provider whose settings can be read
- **THEN** the server answers 409 and changes nothing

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

The server SHALL accept the bind password reference of a provider only when it names an environment variable or a file from the allowlist of the operator, and only for the directory URL that the entry of the allowlist names. The server SHALL send the password to no other directory. The server SHALL read and clear each allowlisted variable at the start, and SHALL read an allowlisted file at each sign-in.

#### Scenario: Never returned
- **WHEN** a site administrator reads a provider
- **THEN** the answer shows the reference and no password

#### Scenario: Outside allowlist
- **WHEN** a create names a variable that is not on the allowlist
- **THEN** the server answers 400 and stores nothing

#### Scenario: Reference of another directory
- **WHEN** a create or a PATCH names a listed reference, and no entry of the operator names it together with the scheme, the host and the port of the directory URL
- **THEN** the server answers 400 and stores nothing

#### Scenario: Rebind to a directory that is not listed
- **WHEN** a rebind of a stored provider names a URL that no entry of the operator names together with the reference of the provider
- **THEN** the server answers 409, and the record, the provider and the sessions stay

#### Scenario: Stored provider that is not on the list
- **WHEN** the operator removes an entry and a person signs in through a stored provider of its directory
- **THEN** the sign-in is refused and no bind is sent

#### Scenario: Entry with no directory URL
- **WHEN** an entry of the list has no directory URL, or a host with a wildcard
- **THEN** the server refuses to start, and the error names the form of an entry and not the text of the entry

#### Scenario: Same host with no TLS
- **WHEN** an entry names `ldaps://ldap.example.org` and a provider has the URL `ldap://ldap.example.org`
- **THEN** the server refuses the reference

#### Scenario: Referral
- **WHEN** a directory answers a bind or a search with a referral to another host
- **THEN** the server opens no connection to that host and sends it no password

#### Scenario: Variable of the server
- **WHEN** the list of the operator names a variable that starts with `DUSTPAN_` and not with `DUSTPAN_LDAP_PASSWORD_`
- **THEN** the server refuses to start and names the prefix that is allowed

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

If a provider uses a plain connection to a non-loopback address while the plain-connection setting is off, then the server SHALL refuse the connection. The rule is the same for a stored and for the static provider. The create, the change, the rebind and each connection SHALL read the setting.

#### Scenario: Plain refused
- **WHEN** a create or a rebind names an ldap:// URL to a non-loopback host with no StartTLS, or a change turns StartTLS off for such a URL, while the setting is off
- **THEN** the server answers 400 with the address and the setting name

#### Scenario: Plain allowed
- **WHEN** the setting is on and the operator listed the ldap:// URL with the password reference
- **THEN** the create, the change and the rebind work and a person can sign in

#### Scenario: Entry with TLS
- **WHEN** the setting is on and the operator listed only the ldaps:// URL of the host
- **THEN** a provider with the ldap:// URL of this host gets no password

#### Scenario: Setting not valid
- **WHEN** the plain-connection setting is missing or not valid
- **THEN** the server treats it as off and refuses the plain URL

#### Scenario: Setting turned off
- **WHEN** the setting changes to off after a plain provider exists
- **THEN** the next sign-in through that provider answers 503 `sign-in.unavailable` with a text that names no cause, the audit entry has the cause, and the record stays

#### Scenario: Name of the local host
- **WHEN** the setting is off and the host of a plain URL is a name such as localhost
- **THEN** the server refuses the connection, because only the resolved address can show a loopback address and the name can resolve to another one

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

### Requirement: Create needs the reach of the people

If the reach of the caller does not cover the reach of each principal of the ID, of each group of such a principal and of each group that maps claims of the ID, then the server SHALL refuse the create of an LDAP provider in the transaction of the create.

#### Scenario: Create for an ID with people
- **WHEN** an ID has a record and people and no stored provider, for example after the operator removed the LDAP flags, and a caller with the action creates an LDAP provider with this ID and one of the people holds an action that the caller does not hold
- **THEN** the server answers 403, stores no provider and writes an audit entry with the outcome `denied` and the missing actions

#### Scenario: People that an administrator made
- **WHEN** an ID has no record and a person that an administrator made, and this person holds an action that the caller does not hold
- **THEN** the server refuses the create with 403

#### Scenario: Create for an ID with no people
- **WHEN** an ID has no people and no mapped group and a caller with the action creates an LDAP provider with this ID
- **THEN** the server answers 201

### Requirement: Change of trust needs the reach of the people

If a change sets another value of a setting in `ldap` other than `userNameAttribute`, `emailAttribute` and `nameAttribute`, then the server SHALL run the reach check of the rebind in the transaction of the change. The same check SHALL run for a change of `enabled` or `autoCreate` from false to true. A change of these two to false SHALL need no reach. The audit entry of the change SHALL have the old and the new value, with the SHA-256 fingerprints of the certificates for `caBundle`.

#### Scenario: Change outside the reach
- **WHEN** a caller with the action changes one of these settings, for example `caBundle`, `userFilter`, `baseDn` or `disabledAttribute`, and a principal of the provider holds an action that the caller does not hold
- **THEN** the server answers 403, changes nothing and writes an audit entry with the outcome `denied` and the missing actions

#### Scenario: Enable outside the reach
- **WHEN** a caller with the action enables a disabled provider, and a principal of the provider holds an action that the caller does not hold
- **THEN** the server answers 403, the provider stays disabled and the audit entry has the outcome `denied` and the missing actions

#### Scenario: Disable outside the reach
- **WHEN** the same caller disables the provider
- **THEN** the server answers 200 and ends its sessions

#### Scenario: Change of settings that the server cannot read
- **WHEN** a change replaces stored settings that the server cannot read
- **THEN** the change needs the reach

#### Scenario: Change of another setting
- **WHEN** the same caller changes another setting, for example `emailAttribute`
- **THEN** the change needs no reach

#### Scenario: StartTLS turned off
- **WHEN** a change turns StartTLS off for an ldap:// URL while the plain-connection setting is on
- **THEN** the audit entry has the old and the new value of `startTLS` and tells that the bind password now goes in clear text

#### Scenario: Rebind to a connection with no TLS
- **WHEN** a rebind moves a stored provider from a connection with TLS to one with no TLS
- **THEN** the audit entry tells that the bind password now goes in clear text

#### Scenario: Empty bundle
- **WHEN** a change removes the certificates of a provider
- **THEN** the audit entry has the old fingerprints and the new value `system roots`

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

#### Scenario: Kept memberships
- **WHEN** the rebind succeeds and memberships from sign-ins through the provider did not end
- **THEN** they stay, and the answer has their number

#### Scenario: Refused request
- **WHEN** the server refuses a create, a change or a rebind
- **THEN** the audit entry has the error code of the answer or the missing actions, and the URL of the request in its normal form, and never a URL with user information, a path or a query
