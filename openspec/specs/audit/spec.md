# audit Specification

## Purpose
The audit capability covers the audit log: the entries that the server writes for each namespace and for the installation, and the hash chain that lets a person check them. Each entry names the actor, the action, the object by its stable ID and what changed, and it commits in the same transaction as the change. Sending the entries to an outside receiver is in the log sinks capability, and the settings for retention are in their own capability.

## Requirements

### Requirement: A stack rename writes an audit entry
The server SHALL append one audit entry in the transaction of a Pulumi stack
rename. The entry SHALL name the stable stack ID as its object ID and the action
`unit:manage`. It SHALL record one change with the key `name`, the old stack
name and the new stack name. The rename and the entry SHALL commit together or
not at all.

#### Scenario: Rename a stack
- **GIVEN** a live stack `acme/web/prod`
- **WHEN** a client renames it to `acme/web/live`
- **THEN** the audit log of `acme` holds one entry with the stack ID as `objectID`, the object `pulumi:acme/web/prod`, and the change `name` from `prod` to `live`

### Requirement: Only a person approves turning the audit chain off

When the server receives an approval of the change of the audit chain to off, it SHALL refuse it unless the caller is a stored principal of kind person, and SHALL write a denied audit entry in the server scope for each refusal.

#### Scenario: A workload approves
- **WHEN** a workload principal approves the change to off
- **THEN** the server answers 403, starts no migration, and writes one denied entry in the server scope

#### Scenario: A subject with no principal row approves
- **WHEN** a subject with no principal row reaches the check of the approval
- **THEN** the check refuses it, and the server writes one denied entry in the server scope

#### Scenario: The principal reader is missing
- **WHEN** the server has no principal reader and an approval of the change to off arrives
- **THEN** the server refuses the approval

### Requirement: The missing organization error names the valid values

The audit list route SHALL answer 400 with a text that names the `organization` parameter and the valid values, a namespace name or `@server`, when the request has no `organization` value.

#### Scenario: No organization value
- **WHEN** a caller lists audit entries with no organization value
- **THEN** the answer is 400 and the text names `organization`, a namespace name and `@server`

### Requirement: A refused revoke by grant ID goes through the denial limiter
The server SHALL record each refused revoke by grant ID (an ID that is not a grant ID, an ID that names no grant, or a grant whose object has no grant actions) as a denied audit entry through the shared denial limiter. The key of the limiter SHALL hold a fixed code for the cause. The reason SHALL name the grant as `grant:<id>` for a valid grant ID and `grant:invalid` for any other text, and SHALL NOT hold other request text. The answer to the caller SHALL stay 404.

#### Scenario: Repeated refusals in one window
- **WHEN** a caller sends 25 revokes of a grant ID that names no grant in one window
- **THEN** the installation log holds one denied entry for that grant, and the next entry of the key holds the count of the others

#### Scenario: A second cause in the same window
- **WHEN** a caller sends many revokes of IDs that are not grant IDs, then one revoke of a grant ID that names no grant, in one window
- **THEN** each cause has its own denied entry
