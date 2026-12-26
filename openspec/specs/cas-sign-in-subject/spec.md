# cas-sign-in-subject Specification

## Purpose
This capability covers the settings of a CAS sign-in provider: the attribute
that identifies a person, the addresses that the server may connect to, and the
public URL that a sign-in needs. It stops at the session. The names, the email
address and the groups of a person are not part of it.

## Requirements

### Requirement: CAS subject from a named attribute

The server SHALL take the subject of a CAS person from the attribute that the provider names, and SHALL refuse a CAS provider without a subject attribute.

#### Scenario: Provider without a subject attribute
- **WHEN** an administrator creates a CAS provider without a subject attribute
- **THEN** the server gives 400 and stores no provider.

#### Scenario: Sign-in with the attribute
- **WHEN** a CAS validation answer has a value for the subject attribute of the provider
- **THEN** the server opens a session for the subject `<provider ID>:<attribute value>`, whatever the CAS user is.

### Requirement: Address of a CAS server

The server SHALL connect to a CAS server on a public address only, unless an operator allows a private-network range with `--cas-allowed-ranges`. A range SHALL never open a loopback, link-local, cloud metadata, unspecified or multicast address. The answer for a CAS provider SHALL show the effective ranges.

#### Scenario: Private address with no range
- **WHEN** an administrator creates a CAS provider whose server URL has a private address, and no range is set
- **THEN** the server gives 400 with a text that names `--cas-allowed-ranges`, and stores no provider.

#### Scenario: Private address inside a range
- **WHEN** an administrator creates a CAS provider whose server URL has an address inside an allowed range
- **THEN** the server stores the provider, a sign-in through it starts, and the answer shows the range in `cas.allowedRanges`.

#### Scenario: Metadata address inside a wide range
- **WHEN** a CAS server URL has a cloud metadata address, and an allowed range holds that address
- **THEN** the server gives 400 and stores no provider.

#### Scenario: Range that is too wide
- **WHEN** the server starts with a CAS range of a loopback or a link-local address, or with fewer than 8 bits for IPv4 or 32 bits for IPv6
- **THEN** the start fails with an error that names the setting.

### Requirement: Public URL for a CAS provider

The server SHALL refuse to store a CAS provider when its public URL is not https, because no CAS sign-in can start.

#### Scenario: Public URL with http
- **WHEN** the public URL is `http://localhost:8080` and an administrator creates a CAS provider
- **THEN** the server gives 400 with a text that names `--public-url`, and stores no provider.
