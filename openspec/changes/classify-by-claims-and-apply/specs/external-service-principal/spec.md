## ADDED Requirements

### Requirement: A rule on a claim or an LDAP entry applies at a sign-in

The server SHALL evaluate a rule on a claim, an LDAP group or an OU at each sign-in. A fact that the server does not know SHALL refuse the sign-in.

#### Scenario: Existing person and apply
- **WHEN** a claim rule is written with `apply` and an existing person who matches signs in
- **THEN** the person becomes a service principal, the sign-in is refused, and an audit entry names the rule

#### Scenario: Existing person and skip
- **WHEN** a claim rule is written with `skip` and an existing person who matches signs in
- **THEN** the person stays a person

#### Scenario: Claim that is not a string
- **WHEN** the token has a list in the claim of the rule
- **THEN** the server refuses the sign-in and writes a denied entry

#### Scenario: Preview of a claim rule
- **WHEN** an administrator previews a claim rule and 3 persons exist
- **THEN** the answer says "not known until the next sign-in" with the number 3

### Requirement: Confirm and apply change the existing persons

`confirm` SHALL classify the set only when its digest is `expectedDigest`. `apply` SHALL classify each person that matches at the write. The write SHALL be one transaction with one audit entry that records the set and its count.

#### Scenario: Confirm with the previewed digest
- **WHEN** the request has `confirm` and the digest of the current set
- **THEN** the server classifies the set

#### Scenario: Stale digest
- **WHEN** a person joined the set after the preview
- **THEN** the answer is 409 `principal.reclassify-stale`, and nothing changes

#### Scenario: Digest of another rule
- **WHEN** the request has the digest of the preview of another glob
- **THEN** the answer is 409 `principal.reclassify-stale`, and nothing changes

#### Scenario: Last site administrator
- **WHEN** the set has the last site administrator who can sign in
- **THEN** the server refuses the whole write, and the audit log has a denied entry

#### Scenario: Large set
- **WHEN** the set has 10,001 persons
- **THEN** the answer is 409 `principal.reclassify-limit`, and nothing changes
