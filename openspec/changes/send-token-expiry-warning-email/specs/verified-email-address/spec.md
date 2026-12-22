## ADDED Requirements

### Requirement: address-from-a-verified-sign-in

The server SHALL store the email address of a person only from a sign-in whose provider states that the address is verified, or whose directory holds it.

#### Scenario: verified claim
- **WHEN** a person signs in through OpenID Connect with `email_verified` equal to `true`
- **THEN** the server stores the address with the ID of the provider

#### Scenario: claim that is not true
- **WHEN** `email_verified` is missing, `false` or a value that is not a JSON boolean
- **THEN** the server stores no address, and the sign-in continues

#### Scenario: directory
- **WHEN** a person signs in through LDAP and the directory entry holds one address
- **THEN** the server stores the address with the ID of the provider

#### Scenario: invalid address
- **WHEN** the verified claim holds a line break, a display name or two addresses
- **THEN** the server stores no address, and the sign-in continues

### Requirement: address-follows-a-verified-statement

The server SHALL replace a stored address when a later sign-in states another verified address, SHALL keep it when a sign-in states none, and SHALL remove it when the link of the person to its provider ends.

#### Scenario: sign-in without a verified address
- **WHEN** the person signs in again with no verified address
- **THEN** the stored address stays

#### Scenario: another verified address
- **WHEN** the person signs in and the provider states another verified address
- **THEN** the next token warning goes to the new address

### Requirement: change-is-announced-to-the-old-address

When a stored address is replaced or removed, the server SHALL write an audit entry, SHALL send one notice to the old address, and SHALL record that no fresh step confirmed the change.

#### Scenario: account taken over at the provider
- **WHEN** another person signs in through the account of the person with a new verified address
- **THEN** the old address gets one email that says when the address changed, and the email does not hold the new address in full

#### Scenario: unlink before the change
- **WHEN** the link ends, and a later sign-in states a new address
- **THEN** the old address gets one notice for each of the two changes, and neither change is confirmed

#### Scenario: two quick changes
- **WHEN** the address changes from A to B, and then to C before any email was sent
- **THEN** A gets one notice and B gets one notice

#### Scenario: no relay
- **WHEN** the address changes on an installation with no SMTP relay
- **THEN** a skipped delivery with the reason `no-sender` exists

#### Scenario: first address
- **WHEN** a person with no stored and no previous address signs in with a verified address
- **THEN** the server stores it and sends no notice

#### Scenario: other notices
- **WHEN** a token warning has the old address as its contact
- **THEN** the server does not send it

### Requirement: no-route-writes-the-address

The server SHALL NOT let a request change the stored address, and SHALL show the person the address that it uses.

#### Scenario: own address
- **WHEN** a person reads `GET /api/dustpan/v1/me/contact`
- **THEN** the answer holds `verifiedEmail` with the stored address of that person, or `null`

#### Scenario: attempt to change it
- **WHEN** a person sends a `PUT`, `PATCH`, `POST` or `DELETE` to `/api/dustpan/v1/me/contact`
- **THEN** the server answers 405 and changes nothing
