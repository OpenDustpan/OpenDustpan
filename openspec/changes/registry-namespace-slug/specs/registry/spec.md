## ADDED Requirements

### Requirement: Registry address with the namespace ID

The install routes of the registry SHALL accept the namespace ID in the place of the namespace name. A value with the form of a namespace ID SHALL always be an ID and never a name.

#### Scenario: Install with the ID
- **WHEN** a client with `registry:read` on the namespace requests a provider, a module or a mirror document under the namespace ID
- **THEN** the answer is the answer of the same request under the namespace name

#### Scenario: Unknown ID
- **WHEN** a client with `registry:read` on the installation requests an ID that no namespace has, also when a namespace has this value as its name
- **THEN** the server answers 404 with the code `registry.not-found`

#### Scenario: No grant on the namespace
- **WHEN** a client without `registry:read` on the namespace requests its ID
- **THEN** the server answers 403, the answer does not hold the name of the namespace, and one denied audit entry names the namespace

#### Scenario: Unknown ID and no grant
- **WHEN** a client without `registry:read` on the installation requests an ID that no namespace has
- **THEN** the server gives the answer of a namespace that the client cannot read, 403 with the code `access.denied`, and writes one denied audit entry in the installation scope

#### Scenario: The namespace read fails
- **WHEN** the store cannot read the namespace of an ID
- **THEN** the server answers 500 with the code `server.internal` and serves nothing

#### Scenario: Hostile value
- **WHEN** a client requests a value that is neither an ID nor a namespace name, for example a path or a line break
- **THEN** the server answers 404 with the code `registry.not-found` and reads nothing

#### Scenario: The name belongs to another namespace
- **WHEN** the namespace that has the name of the ID at the read has another ID
- **THEN** the server answers 404 with the code `registry.not-found`, serves nothing and writes one denied audit entry in the installation scope

### Requirement: New namespace name is not an ID

The server SHALL refuse a new namespace whose name has the form of a namespace ID. A stored namespace with such a name SHALL stay readable.

#### Scenario: Create with a name that has the form of an ID
- **WHEN** a caller creates a namespace with the name `ns-` and 20 lowercase letters or digits
- **THEN** the server answers 400 with the code `namespace.invalid-name` and a text that gives the rule, and stores nothing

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
