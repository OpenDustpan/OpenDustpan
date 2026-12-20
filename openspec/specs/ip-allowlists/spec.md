# ip-allowlists Specification

## Purpose
This capability covers the lists of network addresses that limit console sign-in and CLI access. A site administrator turns the lists on with one switch, and the server denies a request from an address outside an opted-in list. It also sets the limit on the size of a list.

## Requirements

### Requirement: Limit of the list

A write of a list SHALL hold at most 4096 bytes. A write over the limit SHALL answer 400, name the limit and store no change.

#### Scenario: Longest valid list
- **WHEN** a write holds 64 IPv6 entries in the longest form
- **THEN** the server stores the list in both SQL dialects

#### Scenario: List over the limit
- **WHEN** a write holds more than 4096 bytes
- **THEN** the server answers 400, names the limit and stores no change

### Requirement: Conditional append of an audit entry

The audit port SHALL offer one call that appends an entry only when the newest entry of the same action in the same scope differs, and that reads and appends in one transaction under the audit lock of the scope.

#### Scenario: No earlier entry
- **WHEN** the scope has no entry of the action and the decision function answers true
- **THEN** the call appends one entry and answers that it appended

#### Scenario: Same entry
- **WHEN** the newest entry of the action is the same and the decision function answers false
- **THEN** the call appends nothing and answers that it did not append

#### Scenario: Two concurrent calls
- **WHEN** two calls with the same input run together
- **THEN** exactly one entry is appended

#### Scenario: Entry of another action
- **WHEN** an entry of another action is newer than the newest entry of the action
- **THEN** the decision function receives the newest entry of the action and not the entry of the other action

#### Scenario: Stale fence
- **WHEN** the fence of the call is stale
- **THEN** the call is refused and nothing is appended

### Requirement: Conditional append in the creation of a namespace

The namespace creation ports SHALL accept a conditional entry and SHALL append it in the audit scope of the new namespace in the same transaction as the creation.

#### Scenario: Creation and entry commit together
- **WHEN** a namespace is created with a conditional entry and the decision function answers true
- **THEN** the namespace and the entry are stored in one transaction

#### Scenario: Append fails
- **WHEN** the append of the conditional entry fails
- **THEN** the namespace, its grant and its entries are not stored

#### Scenario: Name taken
- **WHEN** the name is taken
- **THEN** the call returns `namespace.ErrAlreadyExists` and nothing is appended

### Requirement: Flag default off

The server SHALL ship with the IP allowlist feature off. A scope that did not opt in SHALL have no list.

#### Scenario: Fresh installation
- **WHEN** the installation never turned the feature on
- **THEN** requests pass with no allowlist check

#### Scenario: Scope that did not opt in
- **WHEN** the feature is on and a namespace has no list
- **THEN** that scope adds no check

### Requirement: Deny when any list denies

When the client address sits outside any opted-in installation or namespace list, the server SHALL answer 403 with the refusing scope. The answer SHALL NOT name a namespace.

#### Scenario: Address misses one list
- **WHEN** the address matches one opted-in list but not another
- **THEN** the server answers 403 with error code access.ip-not-allowed and the scope

### Requirement: Invalid entry

When a write of a list holds an invalid CIDR or address, more than 64 entries, or an empty list for a namespace, the server SHALL answer 400 with error code ip-allowlist.invalid-cidr and store no change.

#### Scenario: Bad CIDR
- **WHEN** a write holds 999.999.0.0/16
- **THEN** the server answers 400 and stores no change

#### Scenario: Too many entries
- **WHEN** a write holds 65 entries
- **THEN** the server answers 400 and stores no change

### Requirement: Check order

When the client address sits outside the opted-in installation list, the server SHALL answer 403 before credential validation. The namespace list SHALL be checked after authentication.

#### Scenario: Denied network
- **WHEN** the address is outside the installation list
- **THEN** the server answers 403 without checking the credential

### Requirement: Refresh of a console session

The server SHALL apply the allowlist check to the refresh of a console session. A refresh from an address outside an opted-in list SHALL NOT renew the session.

#### Scenario: Refresh from a denied address
- **WHEN** a request to the refresh route carries only the refresh cookie and the address is outside an opted-in list
- **THEN** the server answers 403 with error code access.ip-not-allowed and sets no new cookie

#### Scenario: Refresh from an allowed address
- **WHEN** the same request comes from an address inside each opted-in list
- **THEN** the list check admits the request, and the answer is not 403 with error code access.ip-not-allowed

The renewal of the session belongs to the change that adds the refresh handler. This requirement tests only the list check on the refresh path.

### Requirement: Recorded address

The server SHALL check the recorded client address from the installation trusted-proxy handling.

#### Scenario: Spoofed header
- **WHEN** a request carries a proxy header from an untrusted source
- **THEN** the server ignores the header

### Requirement: Denial audit

When a request arrives from outside an opted-in list, the server SHALL write an audit entry with the scope and the address. Each change of a list SHALL write an audit entry.

#### Scenario: Denied request
- **WHEN** a token request arrives from a denied address
- **THEN** the server writes an audit entry

#### Scenario: Change of a list
- **WHEN** a person changes the list of a scope
- **THEN** the server writes an audit entry in the same transaction as the change

### Requirement: Empty list of the installation

The server SHALL refuse to start when the static layer locks `ipAllowlist.enabled` to on and the store holds no usable installation list. The API SHALL refuse a write whose result has the feature on and the installation list empty, with 400, the code `ip-allowlist.empty-list` and an audit entry. The server SHALL store no change. When the feature is on and the installation list is empty at run time, the server SHALL still deny each address for the installation scope.

#### Scenario: Start with the lock on and no list
- **WHEN** the server starts with `--ip-allowlists=true` and the store holds no usable installation list
- **THEN** the server writes an error log line that names the option `--ip-allowlists` and the setting `ipAllowlist.enabled`, gives the command that stores a list, and exits with an error
- **AND** the refused start appends an audit entry with the outcome denied in the `@server` scope

#### Scenario: Start with the lock on and a list that does not decode
- **WHEN** the server starts with `--ip-allowlists=true` and the stored installation list does not decode
- **THEN** the list counts as no list and the server refuses to start

#### Scenario: Write that turns the feature on with no list
- **WHEN** an administrator sets `ipAllowlist.enabled` to true and the store holds no installation list
- **THEN** the server answers 400 with `ip-allowlist.empty-list`, stores no change and appends an audit entry with the caller, the scope and the reason

#### Scenario: Write that empties the list while the feature is on
- **WHEN** the feature is on and an administrator removes the last entry of the installation list
- **THEN** the server answers 400 with `ip-allowlist.empty-list`, stores no change and appends an audit entry

#### Scenario: Empty installation list at run time
- **WHEN** the feature is on and the store holds no installation list
- **THEN** the server answers 403 for each address

#### Scenario: Removed namespace list
- **WHEN** the list of a namespace is removed, or a namespace has no list
- **THEN** the namespace adds no check

### Requirement: Write that locks out the caller

The API SHALL refuse a write whose result has the feature on and an effective installation list that does not hold the caller's address. The address SHALL be the client address that the gate checks, never a forwarded header from a peer that is not trusted. The refusal SHALL be 400 with the code `ip-allowlist.caller-not-listed` and an audit entry. The server SHALL store no change.

#### Scenario: Turn on with a list without the caller
- **WHEN** an administrator at 198.51.100.7 sets `ipAllowlist.enabled` to true and the installation list holds only 203.0.113.0/24
- **THEN** the server answers 400 with `ip-allowlist.caller-not-listed`, stores no change and appends an audit entry

#### Scenario: Replace the list while on
- **WHEN** the feature is on and an administrator at 198.51.100.7 writes an installation list that holds only 203.0.113.0/24
- **THEN** the server answers 400 with `ip-allowlist.caller-not-listed`, stores no change and appends an audit entry

#### Scenario: Forwarded header from a peer that is not trusted
- **WHEN** a peer that is not trusted sends `X-Forwarded-For: 203.0.113.9` and the new list holds only 203.0.113.0/24
- **THEN** the server checks the peer address, answers 400 with `ip-allowlist.caller-not-listed`, stores no change and appends an audit entry

#### Scenario: Lock-out write that also edits a locked key
- **WHEN** the feature is on and the static layer locks a setting
- **AND** an administrator at 198.51.100.7 sends one write that changes that locked setting and leaves an installation list that holds only 203.0.113.0/24
- **THEN** the server answers 400 with `ip-allowlist.caller-not-listed`, stores nothing and appends an audit entry
- **AND** for each write that is both a lock-out and an edit of a locked key, the server answers the lock-out refusal (400) and stores nothing

### Requirement: One switch

The setting `ipAllowlist.enabled` alone SHALL turn the namespace lists on. The static option `--ip-allowlists` SHALL stay as a lock of that switch.

#### Scenario: Setting on, option not set
- **WHEN** the setting `ipAllowlist.enabled` is `true` and the option `--ip-allowlists` does not lock the switch
- **THEN** the lists of the namespaces apply

#### Scenario: Lock off
- **WHEN** the option `--ip-allowlists=false` locks the switch off
- **THEN** no namespace list applies, a change of the setting does not turn it on, and the settings resource answers the switch with `locked: true` and `source: static`

#### Scenario: Lock off is reported
- **WHEN** the server starts with the switch locked off
- **THEN** the server writes a WARN log line that names the switch and an audit entry in the `@server` scope

#### Scenario: Lock on
- **WHEN** the option `--ip-allowlists=true` locks the switch on and the store holds a usable installation list
- **THEN** the lists apply, a change of the setting does not turn them off, and the settings resource answers the switch with `locked: true` and `source: static`

#### Scenario: Switch unreadable
- **WHEN** the gate cannot read the switch
- **THEN** the gate denies the request and writes the denial to the audit log

### Requirement: One switch read for each request

The server SHALL read the switch of the IP allowlists one time for each credentialed request, and the gate of the object checks of that request SHALL use the value for at most 30 seconds. A failed read SHALL leave no value, and the gate SHALL then read the switch and deny when it cannot.

#### Scenario: Value in the context
- **WHEN** the admit step read the switch and an object check runs in the same request
- **THEN** the gate does not read the switch again, and a switch that is on still checks the list

#### Scenario: Stale value
- **WHEN** the value in the context is older than 30 seconds
- **THEN** the gate reads the switch, and an unreadable switch denies

### Requirement: Lock entry of a namespace

When the switch is locked, the server SHALL write one audit entry `ip-allowlist.lock-applied` with the state `off` or `on` in the audit scope of each namespace. It SHALL write a new entry only when the lock state differs from the newest such entry.

#### Scenario: Lock off, namespace entry
- **WHEN** the server starts with the switch locked off and a namespace has no earlier lock entry
- **THEN** the audit scope of the namespace gets one entry `ip-allowlist.lock-applied` with the state `off`, and the settings of the namespace show the switch as locked

#### Scenario: Lock off, second start
- **WHEN** the server starts again with the same lock
- **THEN** the audit scope of each namespace gets no second entry

#### Scenario: Lock changes
- **WHEN** the lock changes from off to on and then to off
- **THEN** the audit scope of each namespace gets one entry for each change

#### Scenario: Lock on, no earlier entry
- **WHEN** the server starts with the switch locked on and a namespace has no earlier lock entry
- **THEN** the audit scope of the namespace gets no entry

#### Scenario: Namespace made under the lock
- **WHEN** a person makes a namespace while the switch is locked off
- **THEN** the audit scope of the namespace gets the entry in the same transaction as the creation

#### Scenario: Entry write fails during the create
- **WHEN** the write of the entry fails during the creation of a namespace
- **THEN** the creation fails and the namespace is not stored

#### Scenario: Start-time record
- **WHEN** the server starts with the switch locked off
- **THEN** the server writes the installation-level WARN and the `@server` entry at each start, and writes the entry of an existing namespace that has none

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

### Requirement: Address check before the lookup

The server SHALL check the client address against the IP allowlist of the namespace in the path before it reads the object of the request, on each authorized route of the tool-neutral APIs, and SHALL answer a refused address with the same 403 for an object that exists and for one that does not exist.

#### Scenario: Unknown object from a refused address
- **WHEN** a signed-in caller from an address outside the allowlist of namespace `acme` reads an object of `acme` that does not exist
- **THEN** the server answers 403 with `access.ip-not-allowed` and writes one audit entry

#### Scenario: Known object from a refused address
- **WHEN** the same caller reads an object of `acme` that exists
- **THEN** the server answers the same 403

#### Scenario: Caller with no read on the namespace
- **WHEN** a signed-in caller with a grant on a collection or a unit of `acme` only, and no read on `acme`, reads an object of `acme` from an address outside the allowlist of `acme`
- **THEN** the server answers the same 403 for an object that exists and for one that does not exist, before it reads the object<<<<<<< ours

### Requirement: View of the namespace list

The server SHALL show the namespace list with the view `/api/dustpan/v1/namespaces/{namespace}/settings/ip-allowlist`. The view SHALL add no rule.

#### Scenario: Same change, two paths
- **WHEN** a person sets the key through the view and another person sets it through the namespace settings
- **THEN** both changes give the same revision, `ETag` and audit entry

#### Scenario: Token caller
- **WHEN** a request to the view carries an access token and widens the list while the fresh step is on
- **THEN** the server answers 403 with error code mfa.fresh-step-required, as the namespace settings route does

#### Scenario: Key outside the view
- **WHEN** a change through the view names a setting whose key does not start with `ipAllowlist.`
- **THEN** the server answers 400 with error code settings.key-unknown and changes nothing

### Requirement: Actions of the namespace list

The settings actions and the action `namespace:manage-ip-allowlist` SHALL govern a read and a change of the namespace list.

#### Scenario: Action of the list
- **WHEN** a caller has `namespace:read-settings` but not `namespace:manage-ip-allowlist`
- **THEN** the server answers 403 for the read of the list

### Requirement: Documented path

The documentation SHALL describe the path of an administrator from the setting call to a denied sign-in, and each command on the page SHALL run as written.

#### Scenario: Follow the page
- **WHEN** an administrator follows docs/guides/ip-allowlists.md
- **THEN** the lists turn on, a namespace opts in, a denied address gets 403 and an allowed address passes

#### Scenario: Real CLIs
- **WHEN** the Pulumi CLI and OpenTofu call the units route with an access token from a denied address and from an allowed address
- **THEN** the denied call gets 403 and the allowed call passes
||||||| original

=======

### Requirement: View of the namespace list

The server SHALL show the namespace list with the view `/api/dustpan/v1/namespaces/{namespace}/settings/ip-allowlist`. The view SHALL add no rule.

#### Scenario: Same change, two paths
- **WHEN** a person sets the key through the view and another person sets it through the namespace settings
- **THEN** both changes give the same revision, `ETag` and audit entry

#### Scenario: Token caller
- **WHEN** a request to the view carries an access token and widens the list while the fresh step is on
- **THEN** the server answers 403 with error code mfa.fresh-step-required, as the namespace settings route does

#### Scenario: Key outside the view
- **WHEN** a change through the view names a setting whose key does not start with `ipAllowlist.`
- **THEN** the server answers 400 with error code settings.key-unknown and changes nothing

### Requirement: Actions of the namespace list

The settings actions and the action `namespace:manage-ip-allowlist` SHALL govern a read and a change of the namespace list.

#### Scenario: Action of the list
- **WHEN** a caller has `namespace:read-settings` but not `namespace:manage-ip-allowlist`
- **THEN** the server answers 403 for the read of the list
>>>>>>> theirs
