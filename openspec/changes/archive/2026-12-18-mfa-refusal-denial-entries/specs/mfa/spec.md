## ADDED Requirements

### Requirement: Recovery code and pending sign-in refusals write a denial entry

Each refusal of `mfa.RecoveryCodeStore` and `mfa.PendingStore` SHALL write one denial entry to the audit log, in the same transaction as the detection of the refusal. The refusals are those of `ReplaceRecoveryCodes`, `UseRecoveryCode`, `CreatePending`, `FailPending` and `CompletePending`. Each of these methods takes the denial entry as an argument, and each adapter refuses a call whose denial entry is not valid before it writes anything. A read failure SHALL roll back and write no denial entry.

#### Scenario: Recovery code for a principal that is not a person
- **WHEN** `ReplaceRecoveryCodes` or `UseRecoveryCode` gets the ID of a principal that is not a person
- **THEN** the call fails with `mfa.ErrInvalid`, stores nothing and one denial entry is in the audit log

#### Scenario: Pending sign-in for a principal that is not a person
- **WHEN** `CreatePending` gets a pending sign-in of a principal that is not a person
- **THEN** the call fails with `mfa.ErrInvalid`, stores nothing and one denial entry is in the audit log

#### Scenario: Completion that is refused
- **WHEN** `CompletePending` gets a nil completion or a zero value
- **THEN** the call fails with `mfa.ErrInvalid`, the pending sign-in stays as it was and one denial entry is in the audit log
