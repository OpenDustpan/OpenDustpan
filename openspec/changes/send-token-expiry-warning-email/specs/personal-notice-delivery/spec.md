## ADDED Requirements

### Requirement: delivery-for-each-recipient

When a notification names persons as recipients, the server SHALL store one delivery for each contact of each person, or one skipped delivery with the reason.

#### Scenario: person with an address
- **WHEN** the owner of a token has a verified address and the token enters a warning level
- **THEN** the relay gets one email for that address

#### Scenario: no address
- **WHEN** the owner has no verified address
- **THEN** a delivery in the state `skipped` with the reason `no-contact` exists

#### Scenario: no relay
- **WHEN** the installation has no SMTP relay
- **THEN** a delivery in the state `skipped` with the reason `no-sender` exists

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
- **THEN** the old address gets no token warning

#### Scenario: notice of the change
- **WHEN** the notice is `principal.email-changed`
- **THEN** the server sends it only to the old address of the change that it names

### Requirement: warnings-stay-private

The server SHALL NOT send a `token.expiry-warning` to a subscription.

#### Scenario: subscription with a matching filter
- **WHEN** a subscription of the installation matches `token.*`
- **THEN** its sink gets no warning of a token

### Requirement: change-notice-stays-private

The server SHALL NOT send `principal.email-changed` to a subscription, and SHALL let only the person of the change read it.

#### Scenario: subscription that matches every type
- **WHEN** a subscription of the installation matches `*`, and the address of a person changes
- **THEN** its sink gets no notice of the change

#### Scenario: person with no server grant
- **WHEN** the address of a Developer with no grant on the server changes
- **THEN** the old address gets the notice

### Requirement: owner-reads-the-own-warning

The server SHALL let the current owner of a token read its `token.expiry-warning` with no grant, and SHALL let no other principal read it.

#### Scenario: Developer with no server grant
- **WHEN** a Developer with no grant on the server owns a token that expires soon
- **THEN** the Developer gets the email

#### Scenario: administrator
- **WHEN** an administrator with every grant does not own the token
- **THEN** the administrator gets no email, and no route shows the warning

### Requirement: warning-waits-for-business-hours

The server SHALL send a personal notice of the severity `info` or `warning` in business hours only, and a `critical` notice at once.

#### Scenario: weekend
- **WHEN** a token enters the 14-day level on a Saturday
- **THEN** the email goes on Monday at 09:00 UTC

#### Scenario: retry at night
- **WHEN** the relay fails at 16:59:45 UTC on a Friday, and the first retry is due 30 seconds later
- **THEN** the next attempt of a `warning` is on Monday at 09:00 UTC

#### Scenario: wait into the next level
- **WHEN** the token enters the 3-day level while the first warning waits
- **THEN** the person gets the email of the 3-day level only, and the first delivery is skipped with the reason `outdated`

### Requirement: own-deliveries

The server SHALL show a person the deliveries to that person, with the reason of each skip.

#### Scenario: why no email came
- **WHEN** a person with no verified address reads `GET /api/dustpan/v1/me/notification-deliveries`
- **THEN** the answer holds the delivery with the state `skipped` and the reason `no-contact`, and no delivery of another person
