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
