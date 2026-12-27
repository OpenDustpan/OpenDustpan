## ADDED Requirements

### Requirement: Publish and install with the immutable namespace ID

The registry SHALL accept a namespace ID for provider and module publication
and installation. It SHALL preserve safe names and enforce the resolved
namespace's permissions, keys, uploads and version uniqueness.

#### Scenario: An administrator publishes from Team_A

- **GIVEN** a trusted key and staged files in Team_A
- **WHEN** the administrator publishes a provider under its namespace ID
- **THEN** real tofu init installs that version under the same ID

#### Scenario: A module shares the same namespace identity

- **WHEN** an authorized publisher uses the ID with a staged module
- **THEN** the release belongs to Team_A and can be installed by ID

#### Scenario: A caller cannot publish

- **WHEN** a caller uses an unknown ID or lacks the publish action
- **THEN** publication fails with 403 and creates no release
- **AND** an unsafe literal name fails validation without consuming uploads

#### Scenario: A safe name keeps working

- **WHEN** a publisher uses a safe name
- **THEN** existing install addresses by name and ID still work
