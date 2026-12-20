## ADDED Requirements

### Requirement: A refused revoke by grant ID goes through the denial limiter
The server SHALL record each refused revoke by grant ID (an ID that is not a grant ID, an ID that names no grant, or a grant whose object has no grant actions) as a denied audit entry through the shared denial limiter. The key of the limiter SHALL hold a fixed code for the cause. The reason SHALL name the grant as `grant:<id>` for a valid grant ID and `grant:invalid` for any other text, and SHALL NOT hold other request text. The answer to the caller SHALL stay 404.

#### Scenario: Repeated refusals in one window
- **WHEN** a caller sends 25 revokes of a grant ID that names no grant in one window
- **THEN** the installation log holds one denied entry for that grant, and the next entry of the key holds the count of the others

#### Scenario: A second cause in the same window
- **WHEN** a caller sends many revokes of IDs that are not grant IDs, then one revoke of a grant ID that names no grant, in one window
- **THEN** each cause has its own denied entry
