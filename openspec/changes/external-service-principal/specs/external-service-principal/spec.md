## ADDED Requirements

### Requirement: External principal keyed by its subject

The server SHALL find the principal of an external account only by its subject, which holds the ID of the provider and the stable ID of the account. It SHALL never find a principal by its username.

#### Scenario: Rename keeps the principal
- **WHEN** the account `system-deploy` is renamed to `system-release`
- **THEN** the principal keeps its ID, its grants and its classification

#### Scenario: A new account with an old name
- **WHEN** an account is deleted and a new account gets the same name
- **THEN** the new account is a new principal with no grant of the old one

### Requirement: A classification rule only classifies

A classification rule SHALL make a matching principal one of the kind `service`, and SHALL never give a grant. A service principal SHALL get no console session, no MFA and no break-glass mark.

#### Scenario: New account that matches
- **WHEN** a rule `system-*` exists and the new account `system-deploy` signs in
- **THEN** the principal has the kind `service` and no grant, the classification names the rule, the answer is 403 `sign-in.refused`, and an audit entry exists

#### Scenario: Later sign-in of a service principal
- **WHEN** a service principal signs in to the console
- **THEN** the answer is 403 `sign-in.refused`, and the audit log has a denied entry

#### Scenario: Factor or break-glass for a service principal
- **WHEN** a request adds a sign-in factor or the break-glass mark to a service principal
- **THEN** the server refuses it, and the audit log has a denied entry

### Requirement: A classification ends the access of a person

When a rule classifies a person, the server SHALL in one transaction end the console sessions, revoke the personal tokens and write an audit entry. The entry SHALL name the rule, the numbers of what ended, the numbers of the groups and grants, and the agents with no active sponsor. The server SHALL keep the records of the sign-in factors, and the factors SHALL not work.

#### Scenario: Person with a session and a passkey
- **WHEN** a rename classifies a person who has a console session, a personal token and a passkey for the second step
- **THEN** the session and the token stop working, the passkey gives no recent sign-in, and its record stays

#### Scenario: Token request at the same time
- **WHEN** a request for a personal token started before the classification
- **THEN** no personal token exists after both

#### Scenario: Groups and grants
- **WHEN** the person is a member of a protected group
- **THEN** the membership stays, and the audit entry gives the number of groups

#### Scenario: Sponsor of an agent
- **WHEN** a rename classifies the last active sponsor of an agent
- **THEN** the audit entry names the agent, and the agent stays enabled

#### Scenario: Saved trigger
- **WHEN** the person saved a trigger before the classification
- **THEN** a start that uses the rights of the saver is refused, and the server records the refusal

#### Scenario: Running job
- **WHEN** a job that the person started runs during the classification
- **THEN** the running phase goes on to its end, each later step of it gets its token, and the audit entry counts the job

#### Scenario: Waiting job
- **WHEN** a job that the person started waits for an approval during the classification, and another person approves it later
- **THEN** no runner can claim the next phase of the job, and the job fails with a record that names the classification

#### Scenario: Save of a trigger during the classification
- **WHEN** the person saves a trigger and the classification commits before the save
- **THEN** the server refuses the save

#### Scenario: Write that fails in the middle
- **WHEN** the audit entry cannot be written
- **THEN** the person stays a person with each session and token

### Requirement: The last site administrator is never classified

The server SHALL refuse a classification that leaves no site administrator who can sign in. A break-glass account and a temporary administrator SHALL never be classified.

#### Scenario: Last site administrator
- **WHEN** a rename would classify the last site administrator who can sign in
- **THEN** the sign-in is refused, nothing changes, and the audit log has a denied entry that names the rule

#### Scenario: Temporary administrator beside the last one
- **WHEN** a rename would classify the last site administrator while a temporary administrator exists
- **THEN** the sign-in is refused, and nothing changes

#### Scenario: Way back for the last site administrator
- **WHEN** the operator makes a temporary administrator with the host command and deletes the rule with its token
- **THEN** the site administrator signs in as a person

#### Scenario: Break-glass account
- **WHEN** the store gets a classification of a break-glass account or a temporary administrator
- **THEN** it refuses the write and changes nothing

### Requirement: Fail toward restriction on a rename

A rename into a glob SHALL classify the person. A rename out of a glob, or between two names of one glob, SHALL change no kind. The first username that the server reads for a person who signed in before SHALL not count as a rename. A person record that never signed in SHALL count as a new account.

#### Scenario: Rename in
- **WHEN** the person `ops-bot` is renamed to `system-ops` and signs in
- **THEN** the principal becomes a service principal, and an audit entry names the rule

#### Scenario: Rename out
- **WHEN** the service principal `system-deploy` is renamed to `deploy` and signs in
- **THEN** it stays a service principal

#### Scenario: First known username
- **WHEN** a person who signed in before and has no stored username signs in with a name that matches
- **THEN** the person stays a person, the server stores the username, and an audit entry names the rule

#### Scenario: Record made before the first sign-in
- **WHEN** an administrator made the person record, and its first sign-in has a name that matches
- **THEN** the principal becomes a service principal with no session

#### Scenario: Rename and rule write at the same time
- **WHEN** a sign-in with a new username that matches runs together with the write of the rule
- **THEN** the principal is a service principal, or it is in the set that the rule write reads

### Requirement: An unknown fact refuses a new account

While a rule exists, the server SHALL refuse a new account when it does not know the username or cannot read a rule. An existing person SHALL continue to sign in. A name that the person typed SHALL not count as a username of the identity provider.

#### Scenario: New account with no username
- **WHEN** a rule exists and a new account signs in with no username
- **THEN** the answer is 403 `sign-in.refused`, no principal exists, and the audit entry names the cause

#### Scenario: Existing person with no username
- **WHEN** a rule exists and an existing person signs in with no username
- **THEN** the sign-in passes, and the stored username does not change

#### Scenario: LDAP with no attribute
- **WHEN** the LDAP configuration names no username attribute and a new account signs in with the typed name `alice` while a rule exists
- **THEN** the server refuses the account and does not match `alice`

#### Scenario: Rule that the server cannot read
- **WHEN** a stored rule is corrupt
- **THEN** the list marks it, a new account is refused, a record that never signed in is refused, a person who signed in before signs in, and an administrator can delete the rule

#### Scenario: Rename while a rule is corrupt
- **WHEN** a person is renamed into a glob and signs in while a rule is corrupt, and an administrator then repairs the rules
- **THEN** the next sign-in makes the person a service principal, and the audit log has an entry for the first one

#### Scenario: Principal row that the server cannot read
- **WHEN** the stored values of one account are corrupt
- **THEN** only this account is refused, the preview gives `unreadable: 1`, and the delete of the classification makes the account a person with no stored username

### Requirement: Glob grammar and exact bytes

The server SHALL refuse a glob that holds only `*`, that is longer than 64 bytes, or that has a byte outside ASCII letters, digits, `-`, `_`, `.`, `@` and `*`. It SHALL compare byte for byte.

#### Scenario: Match everything
- **WHEN** an administrator creates the glob `*` or `**`
- **THEN** the answer is 400 `principal.classification-invalid`, and the server stores nothing

#### Scenario: Case
- **WHEN** a rule `system-*` exists and the username is `System-deploy`
- **THEN** the rule does not match

#### Scenario: Lookalike character
- **WHEN** the username starts with a Cyrillic letter that looks like the Latin letter s
- **THEN** the rule `system-*` does not match

### Requirement: Existing persons at a rule write

A create or an update SHALL carry `existingPrincipals` with `refuse` (the default) or `skip`. No value SHALL change an existing person. The audit entry SHALL record the value, the matches and their count.

#### Scenario: No value and no match
- **WHEN** a rule matches no existing person and the request has no value
- **THEN** the server writes the rule

#### Scenario: No value and matches
- **WHEN** a rule matches 3 existing persons and the request has no value
- **THEN** the answer is 409 `principal.reclassify-refused` with the count 3 and the preview route, and nothing changes

#### Scenario: Skip
- **WHEN** the request has `skip`
- **THEN** the server writes the rule, the 3 persons stay persons, and the answer lists them

#### Scenario: Unknown value
- **WHEN** the request has `existingPrincipals: force`
- **THEN** the answer is 400 `principal.classification-invalid`, and nothing changes

#### Scenario: Rule write and first sign-in at the same time
- **WHEN** a rule write and the first sign-in of a matching account run together
- **THEN** the account is a service principal, or it is in the set that the rule write reads

#### Scenario: Stale update
- **WHEN** an update has an `If-Match` of an older revision
- **THEN** the server refuses it and changes nothing

### Requirement: Preview

The preview SHALL answer the persons that a glob matches, their count, a digest, the number of persons whose username the server does not know, and the number of rows that it cannot read. It SHALL change nothing.

#### Scenario: Preview changes nothing
- **WHEN** an administrator previews a glob
- **THEN** no rule and no principal changes

#### Scenario: Unknown usernames
- **WHEN** 5 persons have no stored username
- **THEN** the answer has `unknownUsernames: 5`

#### Scenario: Large set
- **WHEN** a glob matches 1,001 persons
- **THEN** the answer has the count 1,001 and 1,000 IDs, and says that the list is not complete

### Requirement: Only an administrator makes a person again

Only `DELETE /api/server/principals/{id}/classification` SHALL change a classified principal to a person. The caller SHALL need `server:manage-principals`, a reason, and a reach that covers the principal. What the classification ended SHALL stay ended.

#### Scenario: Person again
- **WHEN** an administrator deletes the classification with a reason
- **THEN** the principal is a person with no owner, its passkey works for the second step, the ended session and token stay ended, and an audit entry has the reason

#### Scenario: Next sign-in after that
- **WHEN** this person signs in with the same username
- **THEN** the person stays a person

#### Scenario: Caller with less reach
- **WHEN** the principal has a right that the caller does not have
- **THEN** the answer is 403, nothing changes, and the audit log has a denied entry

#### Scenario: No reason
- **WHEN** the request has no reason or a reason with a line break
- **THEN** the answer is 400, and nothing changes

#### Scenario: Service principal with no classification
- **WHEN** the request names a service principal that the API made
- **THEN** the answer is 404, and the kind does not change

### Requirement: No service token for an external service principal

The server SHALL refuse a service token for an external service principal, because it cannot check that the account is active in its source. A token of an external service principal, a personal token whose owner is not a person, and another token whose owner is a person SHALL not authenticate. A removal of a classification SHALL revoke each live token of the principal. A restore SHALL refuse a backup in which an external service principal has a live token.

#### Scenario: Service token
- **WHEN** an administrator makes a service token for an external service principal
- **THEN** the answer is 409 `principal.external-token`, no token exists, and the audit log has a denied entry

#### Scenario: Live token that no write of the server made
- **WHEN** the database has a live token of an external service principal, and a request uses the token
- **THEN** the answer is the answer of an unknown token, and the audit log has a denied entry with the token and the reason

### Requirement: Owner and access review

An administrator SHALL set an enabled person as the owner of an external service principal. The owner SHALL get no right from it. The access review SHALL show the username, the rule, the time and the owner.

#### Scenario: Principal with no owner
- **WHEN** a classified principal has no owner
- **THEN** the access review lists it with no owner

#### Scenario: Owner that is no person
- **WHEN** the request names a service principal or a disabled person as the owner
- **THEN** the server refuses it

#### Scenario: Owner of another principal
- **WHEN** the request names an owner for a person or for a service principal that the API made
- **THEN** the server refuses it

### Requirement: Backup and restore

A backup SHALL hold the rules and the classifications. A restore SHALL refuse a classification of a principal that is not of the kind `service`, and SHALL keep the current rows when the caller has no `server:restore-access`.

#### Scenario: Changed backup
- **WHEN** a backup classifies a principal of the kind `person`
- **THEN** the restore fails and changes nothing

#### Scenario: Restore with no access right
- **WHEN** the caller has no `server:restore-access`
- **THEN** the current rules and classifications stay
