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

When the feature is on and the installation list is empty, the server SHALL deny each address for the installation scope. A namespace with no list SHALL have no check.

#### Scenario: Empty installation list
- **WHEN** the feature is on and the installation list is empty
- **THEN** the server answers 403 for each address

#### Scenario: Removed namespace list
- **WHEN** the list of a namespace is removed
- **THEN** the namespace adds no check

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
- **WHEN** the option `--ip-allowlists=true` locks the switch on
- **THEN** the lists apply, a change of the setting does not turn them off, and the settings resource answers the switch with `locked: true` and `source: static`

#### Scenario: Switch unreadable
- **WHEN** the gate cannot read the switch
- **THEN** the gate denies the request and writes the denial to the audit log
