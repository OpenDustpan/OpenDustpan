## ADDED Requirements

### Requirement: Signed file URL shared URL

When one instance signs a registry file URL with the sign step, the server SHALL accept that URL with the verify step on every instance of the same installation inside 360 seconds from signing. The key SHALL be the purpose key `opendustpan registry-file-url v1` of the session key ring.

#### Scenario: Cross-instance verify
- **WHEN** one instance signs a provider file URL with the sign step and another instance receives the GET inside 360 seconds
- **THEN** the second instance returns the file bytes with HTTP 200

#### Scenario: Foreign namespace refused
- **WHEN** a caller presents a URL signed for another namespace
- **THEN** the server answers registry.signature-invalid

### Requirement: Signed file URL verify refuses bad URL

If a signed registry file URL checked by the verify step is altered, foreign, expired or of unknown version, then the server SHALL refuse it with registry.signature-invalid.

#### Scenario: Tamper refused
- **WHEN** a caller alters one byte of the signature
- **THEN** the server answers registry.signature-invalid and writes no file bytes

#### Scenario: Unknown version
- **WHEN** a caller presents v=2
- **THEN** the server answers registry.signature-invalid

#### Scenario: Expired URL
- **WHEN** a caller presents the URL after 360 seconds from signing
- **THEN** the server answers registry.signature-invalid

#### Scenario: Retired session key
- **WHEN** a caller presents a URL whose session key version is retired
- **THEN** the server answers registry.signature-invalid and writes a denied audit entry

### Requirement: Signed file URL grant at sign

When a caller without the registry read grant asks the sign step for a signed file URL, the server SHALL refuse the request.

#### Scenario: No grant
- **WHEN** a caller without the grant asks the sign step for a URL
- **THEN** the server makes no URL

### Requirement: Signed file URL store outage

When the database is not available, or the session key ring cannot give a key, the server SHALL answer a sign request in the 503 shape of database-outage-503-shape.

#### Scenario: Outage
- **WHEN** the database is down during a sign request
- **THEN** the server answers in the 503 shape of database-outage-503-shape and makes no URL
