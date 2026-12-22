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

### Requirement: address-follows-its-provider

The server SHALL remove a stored address when a later sign-in through the same provider states no verified address, and when the link of the person to that provider ends.

#### Scenario: address removed at the provider
- **WHEN** the person signs in again through the same provider with no verified address
- **THEN** the server holds no address for the person

#### Scenario: other provider without an address
- **WHEN** the person signs in through another provider that states no address
- **THEN** the stored address stays

### Requirement: no-route-writes-the-address

The server SHALL NOT let a request change the stored address, and SHALL show the person the address that it uses.

#### Scenario: own address
- **WHEN** a person reads `GET /api/dustpan/v1/me/contact`
- **THEN** the answer holds `verifiedEmail` with the stored address of that person, or `null`

#### Scenario: attempt to change it
- **WHEN** a person sends a `PUT`, `PATCH`, `POST` or `DELETE` to `/api/dustpan/v1/me/contact`
- **THEN** the server answers 405 and changes nothing
