## ADDED Requirements

### Requirement: Allowed networks setting

The server SHALL expose profileProviderNetworks and profileCACertificates as installation settings with an empty default, and SHALL let a profile provider call reach a private address only through an entry of profileProviderNetworks for the namespace of the call.

#### Scenario: Empty default
- **WHEN** profileProviderNetworks is empty
- **THEN** the dial fails with ErrRefused for each private, link-local and loopback address, and a public address passes.

#### Scenario: Scoped host port
- **WHEN** profileProviderNetworks lists a host:port with namespace IDs
- **THEN** the dial to that host and port succeeds for a listed namespace and fails for another namespace and another port.

#### Scenario: Never opened
- **WHEN** an entry holds or names a loopback, link-local, cloud metadata or reserved address
- **THEN** the dial to that address fails with ErrRefused for each namespace.

### Requirement: CA certificates setting

When an operator saves profileCACertificates, the server SHALL accept only a base64 PEM bundle of at most 16 CA certificates, and SHALL trust them in addition to the system roots.

#### Scenario: Bad bundle
- **WHEN** the value is not base64, holds a block that is not a CERTIFICATE, holds a certificate that is not a CA, or holds text outside the blocks
- **THEN** the save fails with settings.value-invalid and the stored value stays unchanged.

### Requirement: Setting value guard

When an operator saves profileProviderNetworks, the server SHALL refuse a /0 network, a link-local range, a loopback address and a namespace that is not a namespace ID.

#### Scenario: Refused network entry
- **WHEN** an entry names /0, a link-local range, a loopback address or a namespace name
- **THEN** the save fails with settings.value-invalid and the stored value stays unchanged.

#### Scenario: Static value that does not parse
- **WHEN** a flag, a variable or the configuration file gives a value that does not parse
- **THEN** the server does not start, and the message names the flag and not the value.

### Requirement: Setting change record

When an operator changes a profile provider setting, the server SHALL write an audit entry for the change.

#### Scenario: Setting change audit
- **WHEN** an operator changes a profile provider setting, or a change is refused
- **THEN** the server writes an audit entry with the outcome.

### Requirement: Weaker setting needs fresh step

While freshAuthEnabled is on, when an operator widens profileProviderNetworks or adds a certificate to profileCACertificates, the server SHALL need a fresh authentication step for the change.

#### Scenario: Fresh step missing
- **WHEN** freshAuthEnabled is on and an operator widens the list without a fresh step
- **THEN** the server answers 403 with the error code mfa.fresh-step-required and changes nothing.
