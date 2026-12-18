# mfa Specification

## Purpose
Multi-factor authentication (MFA) asks a person who signs in with a password to also prove identity with a second factor. This capability covers the storage of the second factors (TOTP factors and recovery codes) and of pending sign-ins. The gate, the sign-in route and the user path come in the change mfa.

## Requirements

### Requirement: pending-store-adapters

The SQLite and the PostgreSQL store SHALL implement `mfa.PendingStore`, `mfa.RecoveryCodeStore` and `stepup.TOTPStore`, and each adapter SHALL run the conformance suites of the ports. A store keeps the digest of a code or of a pending secret and the sealed TOTP secret, never a plain code or secret.

#### Scenario: Digest only
- **WHEN** a test reads each row of the three ports
- **THEN** no row holds a plain code or a plain pending secret

### Requirement: completion-value-rejects-incomplete-parts

The pending sign-in port SHALL take the session, the digest of its secret and the audit entry of a completion as one value, and the only constructor of that value SHALL return `ErrInvalid` for a zero session ID, a zero digest or an entry with no action.

#### Scenario: Zero session ID
- **WHEN** a caller builds a completion with a session that has no ID
- **THEN** the constructor returns `ErrInvalid`

#### Scenario: Zero digest
- **WHEN** a caller builds a completion with a zero digest
- **THEN** the constructor returns `ErrInvalid`

#### Scenario: Entry with no action
- **WHEN** a caller builds a completion with an audit entry that has no action
- **THEN** the constructor returns `ErrInvalid`

### Requirement: sign-in-step-use-keeps-step-up-counters

The TOTP port SHALL have one method that accepts a time step for a sign-in with the single-use rule of the step-up, and the method SHALL change no step-up counter, lock or disable. The method SHALL refuse a TOTP factor that the step-up failures disabled, with `stepup.ErrDisabled`, until a reset, and SHALL append one audit entry for the refusal. A temporary step-up lock SHALL NOT block a sign-in.

#### Scenario: Step-up lockout
- **WHEN** the step-up of a person is locked and the person gives a valid TOTP code at the sign-in
- **THEN** the server accepts the code and issues a session

#### Scenario: Disabled factor
- **WHEN** the step-up failures disabled the TOTP factor of a person and the person gives a valid TOTP code at the sign-in
- **THEN** the server refuses the sign-in step and the audit log has one entry for the refusal
- **AND** the factor stays disabled until a reset

#### Scenario: Wrong sign-in codes
- **WHEN** a person gives wrong TOTP codes at the sign-in
- **THEN** the step-up failure count of the person does not change

### Requirement: sign-in-failures-lock-the-factor

The TOTP port SHALL count each failed TOTP check at the sign-in on the factor, apart from the step-up count, across all pending sign-ins. After 5 failed checks the factor SHALL refuse each sign-in step with `ErrLocked` until the lock duration ends, and SHALL append one audit entry for each refusal. A success SHALL set the count to 0.

#### Scenario: Guesses across pending sign-ins
- **WHEN** a person who has the password fails 5 TOTP checks in 5 different pending sign-ins
- **THEN** the factor refuses the next sign-in step, also with a good code, with `ErrLocked`, and the refusal has an audit entry

#### Scenario: Success resets the count
- **WHEN** 4 checks failed and the next code is good
- **THEN** the sign-in succeeds and the count is 0

### Requirement: restore-keeps-second-factor-safe

A restore SHALL NOT make a used recovery code valid again, and SHALL NOT make a used step valid again. A restore SHALL NOT end a lock of a TOTP factor (the step-up lock or the sign-in lock) while the restored data holds a factor of the same person. The restore SHALL match a lock to a person, not to a factor ID. If the restored data holds no factor of the person, the lock ends with the attempts row of the factor, and the restore SHALL write one audit entry with the count of such factors. If the match cannot be made, the lock SHALL carry over (fail closed). A restore SHALL leave no TOTP attempts row of a person that the restored data does not have.

A restore that loses the disable of a factor SHALL write one audit entry for each such factor. There is no exception. The ConfirmTOTP, EnrollTOTP, ResetTOTP and AcceptStep refusals SHALL write their denial entry in the same transaction as the refusal. The AcceptStep refusals are `ErrNotFound` (no reservation), `ErrExpired` (an expired reservation), `ErrUsed` (a consumed reservation, or a step that is not higher than the stored step) and `ErrDisabled` (any reservation of a factor that the step-up failures disabled, also the reservation of the attempt that disabled it). The server audits each call that reaches it, so the refusal of a stale reservation for a disabled factor writes its denial entry as the other refusals do. The entry is added; no guard is removed. There is no exception.

A backup SHALL carry no recovery code, and a restore that replaces access SHALL empty the recovery codes and, when it removes one or more codes, write one audit entry that names the reason. A restore that removes no recovery code SHALL write no such entry.

#### Scenario: Older backup and a used recovery code
- **WHEN** a person uses a recovery code and a restore of an older backup replaces access
- **THEN** the code is refused and the audit log has one entry that names the removal of the recovery codes

#### Scenario: Restore with no recovery code
- **WHEN** a restore of an older backup replaces access and no recovery code exists
- **THEN** the audit log has no entry about recovery codes

#### Scenario: Refused step with a denial entry
- **WHEN** `AcceptStep` gets a step that is not higher than the stored step
- **THEN** it returns `stepup.ErrUsed`
- **AND** one denial entry is in the audit log, written in the same transaction as the refusal

#### Scenario: Stale reservation of a disabled factor
- **WHEN** `AcceptStep` gets a reservation of a factor that the step-up failures disabled
- **THEN** it returns `stepup.ErrDisabled`
- **AND** exactly one denial entry is in the audit log, written in the same transaction as the refusal

#### Scenario: Reservation of the attempt that disabled the factor
- **WHEN** `AcceptStep` gets the reservation of the attempt whose failure count disabled the factor
- **THEN** it returns `stepup.ErrDisabled`, also for a valid code
- **AND** the reservation stays unconsumed and exactly one denial entry is in the audit log

#### Scenario: Valid reservation after a lock
- **WHEN** a lock has been set by the same attempt or by a concurrent attempt, and `AcceptStep` gets a valid reservation
- **THEN** the step is accepted, because a lock only stops new attempts

#### Scenario: Restore during a lock
- **WHEN** a TOTP factor is locked and a restore of an older backup runs
- **THEN** the lock holds after the restore
- **AND** a step that the person used before the restore stays refused

#### Scenario: Factor not in the backup
- **WHEN** a restore replaces access and the restored data holds no factor of a person who has a TOTP attempts row
- **THEN** no attempts row of that person stays and the audit log has one entry that gives the count

#### Scenario: Locked factor enrolled after the backup
- **WHEN** a TOTP factor is locked, the person enrolled it after the backup, a restore of that backup replaces access, and the restored data holds no factor of the person
- **THEN** the lock ends with the attempts row of the factor
- **AND** the audit log has one entry that gives the count of such factors

#### Scenario: Second restored factor of the same person
- **WHEN** a TOTP factor is locked, the person enrolled it after the backup, and the restored data holds another factor of the same person
- **THEN** the lock carries over to the person, and the sign-in with the restored factor is refused with `ErrLocked` until the lock duration ends
- **AND** the refusal has an audit entry

#### Scenario: Restore loses a disable
- **WHEN** a person disabled a factor, and a restore of an older backup replaces access with the factor enabled
- **THEN** the audit log has one entry for that factor

#### Scenario: Refusal and denial entry
- **WHEN** ConfirmTOTP, EnrollTOTP or ResetTOTP refuses a call
- **THEN** the denial entry is written in the same transaction as the refusal
- **AND** no refusal exists without its entry

#### Scenario: Restore of a damaged second-factor row
- **WHEN** a restore reads a TOTP factor row with a sealed value, a flag, a number, a text or a failure count that the check of the row refuses
- **THEN** the restore fails as `ErrCorrupt` and writes exactly one failure entry
- **AND** the restore row and the failure entry hold only the stable text of the sentinel, and no value from the backup
- **AND** the server log line names the table and the column of the check, and does not hold the bad value
- **AND** no second-factor row of the backup is applied

### Requirement: second-factor-writes-refuse-non-person

Each write of an adapter of `stepup.TOTPStore`, `mfa.RecoveryCodeStore` and `mfa.PendingStore` that takes a principal ID SHALL refuse a principal that is not a person, in the same transaction that locks the principal row, with the refusal that the passkey store gives: the sentinel of the port (`stepup.ErrInvalid` for the TOTP port, `mfa.ErrInvalid` for the other two) wrapped with `principal.ErrNotFound`. The writes are `EnrollTOTP`, `ReplaceRecoveryCodes`, `UseRecoveryCode` and `CreatePending`. A refused write SHALL leave no row, as the passkey store does. A principal that does not exist SHALL get the same refusal. No principal of another kind can hold a second factor.

#### Scenario: Agent ID on a TOTP enroll
- **WHEN** `EnrollTOTP` gets the ID of a principal of the kind `agent`
- **THEN** the call returns `stepup.ErrInvalid` wrapped with `principal.ErrNotFound` and the store holds no factor of that ID

#### Scenario: Agent ID on a recovery code write
- **WHEN** `ReplaceRecoveryCodes` or `UseRecoveryCode` gets the ID of a principal of the kind `agent`
- **THEN** the call returns `mfa.ErrInvalid` wrapped with `principal.ErrNotFound` and the store holds no code of that ID

#### Scenario: Agent ID on a pending sign-in
- **WHEN** `CreatePending` gets a pending sign-in whose person ID is the ID of a principal of the kind `agent`
- **THEN** the call returns `mfa.ErrInvalid` wrapped with `principal.ErrNotFound` and the store holds no pending sign-in for that ID

#### Scenario: Missing principal
- **WHEN** one of the four writes gets an ID that no principal has
- **THEN** the call returns the same refusal and the store holds no row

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
