## ADDED Requirements

### Requirement: agent-step-is-audited

When an agent acts under an approval, the server SHALL write one audit entry whose agent block holds the approval ID, and SHALL write the reason in the `Reason` field of the entry.

#### Scenario: tool-call-under-approval
- **WHEN** an agent calls a tool in a live Dusty session, under an approval, with a valid reason
- **THEN** one entry exists with the agent block that holds the approval ID, and with the reason

### Requirement: denied-agent-call-is-audited

When an agent call is refused because no approval matches it or because its approval or its Dusty session ended, the server SHALL write one denial entry that names the approval where known and the cause.

#### Scenario: call-outside-the-scope
- **WHEN** an agent calls a tool that no approval matches, or after its approval or its Dusty session ended
- **THEN** one denial entry exists that names the approval where known and the cause

#### Scenario: unknown-approval
- **WHEN** an agent call carries an approval ID that passes the ID format check but names no approval
- **THEN** the server refuses the call, and one denial entry exists that stores the ID in `approvalID` and says "unknown approval"

#### Scenario: malformed-approval-id
- **WHEN** an agent call carries an approval ID that fails the ID format check
- **THEN** the server refuses the call, and one denial entry exists that stores no part of the value and says "malformed approval ID"

### Requirement: invalid-reason-is-refused

The reason SHALL come from the call. When an agent call carries a reason that `audit.ValidateReason` refuses, the server SHALL refuse the call with `audit.reason-invalid`, SHALL repeat nothing of the input and SHALL write no entry.

#### Scenario: invalid-reason
- **WHEN** an agent call carries an invalid reason
- **THEN** the server answers 400 with `audit.reason-invalid` and writes no entry

### Requirement: failed-append-refuses-the-step

When the audit append of an agent step fails, the server SHALL refuse the step with no effect.

#### Scenario: append-fails
- **WHEN** the append of an agent step fails
- **THEN** the step has no effect, no step entry exists, and the server answers 503 with the NEW code `audit.entry-write-unavailable`

#### Scenario: denial-append-fails
- **WHEN** an agent call is refused and the append of its denial entry fails
- **THEN** the call has no effect, and the server answers 503 with the NEW code `audit.entry-write-unavailable`

### Requirement: read-agent-entries

When an authorized caller lists audit entries, the server SHALL return the agent block and the reason of each agent entry, and SHALL refuse a read of a scope that the caller may not read.

#### Scenario: list-entries
- **WHEN** an authorized caller lists the entries
- **THEN** each agent entry returns its agent block and its reason

#### Scenario: cross-namespace-read
- **WHEN** a caller with a token of one namespace reads the entries of another
- **THEN** the server answers 404 with `audit.entry-not-found`

### Requirement: chain-covers-the-approval

The chain check SHALL include the approval ID and the reason of each agent entry, with no block version and no path for old entries.

#### Scenario: chain-passes
- **WHEN** a caller checks a chain that holds agent entries
- **THEN** the check passes

#### Scenario: tampered-entry
- **WHEN** the approval ID or the reason of a stored entry was changed or removed
- **THEN** the check fails and names the first bad sequence number

### Requirement: reads-fail-fast-in-a-database-gap

When a caller lists entries or checks the chain while the database is unavailable, the server SHALL answer 503 with `Retry-After: 5` and `audit.entry-read-unavailable`.

#### Scenario: read-during-a-gap
- **WHEN** the database is unavailable
- **THEN** the server answers 503 with `Retry-After: 5` and `audit.entry-read-unavailable`

### Requirement: installation-scope-steps-are-audited

When an agent acts on an object with no namespace, the server SHALL write the entry in the installation scope chain.

#### Scenario: installation-step
- **WHEN** an agent acts on an object with no namespace
- **THEN** one entry exists in the installation scope chain with the block and the reason
