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

#### Scenario: Change without the list action
- **WHEN** a caller with `namespace:manage-settings` and without `namespace:manage-ip-allowlist` on the namespace changes the key
- **THEN** the server answers 403, stores no change and writes an audit entry with outcome `denied`

#### Scenario: Read without the list action
- **WHEN** a caller without `namespace:manage-ip-allowlist` on the namespace reads the namespace settings
- **THEN** the answer does not show the key

#### Scenario: Stored value does not decode
- **WHEN** the stored value of the key does not decode
- **THEN** the gate denies the request and writes the denial to the audit log

### Requirement: Namespace lists hold for every credential

The list of a namespace SHALL apply to every credential of a principal, the bootstrap admin token, a runner token and a job token included. The server SHALL NOT have an option that exempts a credential from the list of a namespace.

#### Scenario: Bootstrap admin token from a denied address
- **WHEN** a request with the bootstrap admin token calls a namespace route from an address outside the list of that namespace
- **THEN** the server answers 403 with error code access.ip-not-allowed and writes an audit entry with outcome `denied`

#### Scenario: Runner token or job token from a denied address
- **WHEN** a request with a runner token or a job token calls a namespace route from an address outside the list of that namespace
- **THEN** the server answers 403 with error code access.ip-not-allowed and writes an audit entry with outcome `denied`

### Requirement: Namespace list write runs no break-glass count

The guard of the working break-glass accounts SHALL NOT count network reach. A write of the key `ipAllowlist.namespace` SHALL NOT run the count of working break-glass accounts, and SHALL NOT answer principal.no-working-break-glass.

#### Scenario: List write that leaves every break-glass person outside
- **WHEN** a site administrator writes a list that holds no address of any break-glass person, and the other checks of the list pass
- **THEN** the server accepts the write and does not count the working break-glass accounts

### Requirement: Removed route of the namespace list

The server SHALL NOT serve the route `/api/server/namespaces/{namespace}/ip-allowlist`.

#### Scenario: Legacy path
- **WHEN** a client calls the legacy path
- **THEN** the server answers 404, and the API description does not list the path
