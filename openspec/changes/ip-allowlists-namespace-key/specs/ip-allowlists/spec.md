## ADDED Requirements

### Requirement: List of a namespace

The server SHALL hold the list of a namespace as the setting `ipAllowlist.namespace` of the namespace settings resource. A change that widens or clears the list SHALL need a fresh step when the installation requires it. A change that narrows the list SHALL need none. The namespace scope SHALL hold no empty list. A namespace with no value SHALL have no list.

#### Scenario: Set through the settings
- **WHEN** a person sets the key with `PATCH /api/dustpan/v1/namespaces/{namespace}/settings`
- **THEN** the server stores the list, shows the effective value and its source, and writes an audit entry

#### Scenario: Widen
- **WHEN** a session without a fresh step widens the list
- **THEN** the server answers 403 with error code mfa.fresh-step-required and stores no change

#### Scenario: Narrow
- **WHEN** a session without a fresh step narrows the list
- **THEN** the server stores the change

#### Scenario: Stored value does not decode
- **WHEN** the stored value of the key does not decode
- **THEN** the gate denies the request and writes the denial to the audit log

### Requirement: Removed route of the namespace list

The server SHALL NOT serve the route `/api/server/namespaces/{namespace}/ip-allowlist`.

#### Scenario: Legacy path
- **WHEN** a client calls the legacy path
- **THEN** the server answers 404, and the API description does not list the path
