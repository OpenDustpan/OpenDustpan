## ADDED Requirements

### Requirement: delivery-for-each-recipient

When a notification names persons as recipients, the server SHALL store one delivery for each contact of each person, or one skipped delivery with the reason.

#### Scenario: person with an address
- **WHEN** the owner of a token has a verified address and the token enters a warning level
- **THEN** the relay gets one email for that address

#### Scenario: no address
- **WHEN** the owner has no verified address
- **THEN** a delivery in the state `skipped` with the reason `no-contact` exists, and an audit entry names the reason

#### Scenario: no relay
- **WHEN** the installation has no SMTP relay
- **THEN** a delivery in the state `skipped` with the reason `no-sender` exists, and an audit entry names the reason

#### Scenario: group as a recipient
- **WHEN** a notification names a group or the administrators
- **THEN** a skipped delivery with the reason `not-a-person` exists

#### Scenario: repeated round
- **WHEN** two instances route the same notification
- **THEN** one delivery for the person and the address exists

### Requirement: check-before-each-attempt

Before each attempt, the server SHALL check that the address is still the address of the person and that the notification is still true.

#### Scenario: rotated token
- **WHEN** a person rotates the token after the warning was stored and before the email was sent
- **THEN** the server sends no email, and the delivery is skipped with the reason `outdated`

#### Scenario: disabled person
- **WHEN** the person is disabled before the email was sent
- **THEN** the server sends no email

#### Scenario: changed address
- **WHEN** the stored address changed after the routing
- **THEN** the old address gets no email

### Requirement: warnings-stay-private

The server SHALL NOT send a `token.expiry-warning` to a subscription.

#### Scenario: subscription with a matching filter
- **WHEN** a subscription of the installation matches `token.*`
- **THEN** its sink gets no warning of a token
