## ADDED Requirements

### Requirement: Show how the server finds the client address

When a principal with the read action reads the settings of the installation, the server SHALL answer the trusted proxies, the forwarding header that it reads, and the time and the peer address of the last request with a forwarding header from a peer that is not a trusted proxy. The server SHALL write at most one log warning in an hour for such requests. The server SHALL never show or log the value of the header, and SHALL never trust a peer because of it.

#### Scenario: Forged forwarding header
- **WHEN** a peer that is not a trusted proxy sends requests with a forwarding header
- **THEN** the settings show the peer, the log has one warning, neither holds the value of the header, and the trusted proxies stay the same

### Requirement: Show the limits of the passkey sign-in

When a principal with the read action reads the settings of the installation, the server SHALL answer the effective limits of the passkey sign-in. The answer SHALL be null when the server has no passkeys. A patch SHALL NOT change these values.

#### Scenario: Read the limits
- **WHEN** a principal reads the settings of an installation with passkeys
- **THEN** the answer holds the limits of the starts, the failures, the checks and the used challenges
