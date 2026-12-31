## ADDED Requirements

### Requirement: Address of the trusted-header key URL

The server SHALL connect to the key URL of a trusted header on a public address
only, unless an operator allows a private-network range with
`--header-allowed-ranges`. A range SHALL never open a loopback, link-local,
cloud metadata, unspecified or multicast address. A CAS range SHALL never open
a key URL, and a key URL range SHALL never open a CAS server. The answer of a
header provider SHALL show the effective ranges in `header.allowedRanges`.

#### Scenario: Private address with no range
- **WHEN** an administrator creates a header provider whose key URL has a private address, and no header key range is set
- **THEN** the server gives 400 with a text that names `--header-allowed-ranges`, and stores no provider

#### Scenario: Private address inside a range
- **WHEN** a header provider key URL has an address inside an allowed header key range
- **THEN** the server stores the provider, and the answer shows the range in `header.allowedRanges`

#### Scenario: Metadata address inside a wide range
- **WHEN** a header key URL has a cloud metadata address, and a header key range holds that address
- **THEN** the server gives 400 and stores no provider

#### Scenario: Another range
- **WHEN** a header key URL has a private address outside the allowed header key range
- **THEN** the server gives 400 and stores no provider

#### Scenario: Range that is too wide
- **WHEN** the server starts with a header key range of a loopback or link-local address, or with fewer than 8 bits for IPv4 or 32 bits for IPv6
- **THEN** the start fails with an error that names the setting
