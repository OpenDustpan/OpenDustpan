# gate-config-audit Specification

## Purpose
Gate configuration writes change what the platform allows. This capability covers the audit entry of a write that the server refuses. It does not cover the entry of a write that succeeds.

## Requirements

### Requirement: A refused gate configuration write is audited

The server SHALL write one audit entry for each refused write or delete of a gate, an access limit, an approval rule or an approval default. The entry SHALL name the caller, the object, the error code and the time.

#### Scenario: A missing approver
- **WHEN** An administrator sends an approval default with an approver user that does not exist.
- **THEN** The server answers 422 and writes one denied entry with the reason `gate.approvers-user-missing`.

#### Scenario: A malformed name
- **WHEN** An administrator sends an approval rule with a group name that is not valid.
- **THEN** The server answers 422 and writes one denied entry with the error code of the answer.
