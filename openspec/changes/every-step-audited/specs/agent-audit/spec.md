## ADDED Requirements

### Requirement: agent-step-is-audited

When the server adapter of the `ToolAuditor` port records an allowed tool call, it SHALL write one audit entry whose agent block holds the approval ID, and SHALL write the reason in the `Reason` field of the entry.

#### Scenario: tool-call-under-approval
- **WHEN** the adapter records an allowed tool call with a well-formed approval ID and a valid reason
- **THEN** one entry exists with the agent block that holds the approval ID, and with the reason

#### Scenario: allowed-record-with-malformed-approval-id
- **WHEN** the adapter records an allowed tool call whose approval ID fails the ID format check
- **THEN** the adapter returns an error and writes no entry

### Requirement: denied-agent-call-is-audited

When the adapter records a refused tool call, it SHALL write one denial entry that names the approval where known and the cause. The denial entry SHALL have `Entry.Outcome` `denied`, and SHALL hold the denial text and the cause in the existing field `Entry.Reason` of `audit.Entry` (`pkg/audit`). It SHALL add no field to `audit.Entry`.

#### Scenario: call-outside-the-scope
- **WHEN** the adapter records a refused call with a cause and a well-formed approval ID or no approval ID
- **THEN** one denial entry exists with `Entry.Outcome` `denied`, that names the approval where known, and whose `Entry.Reason` holds the cause

#### Scenario: unknown-approval
- **WHEN** the adapter records a refused call whose approval ID passes the ID format check and whose cause is "unknown approval"
- **THEN** one denial entry exists that stores the ID in `approvalID` and says "unknown approval"

#### Scenario: malformed-approval-id
- **WHEN** the adapter records a refused call whose approval ID fails the ID format check
- **THEN** one denial entry exists that stores no part of the value and says "malformed approval ID"

### Requirement: invalid-reason-is-refused

The reason SHALL come from the call. When an agent call carries a reason that `audit.ValidateReason` refuses, the server SHALL refuse the call with `audit.reason-invalid`, SHALL repeat nothing of the input, and SHALL write one denial entry whose `Entry.Reason` is the fixed text "reason not valid" and that holds no part of the invalid value. The adapter SHALL check the reason again and SHALL write no entry for a record whose reason `audit.ValidateReason` refuses.

#### Scenario: refused-reason-denial-entry
- **WHEN** the adapter records the denial of a call with an invalid reason, with the fixed reason text "reason not valid"
- **THEN** one denial entry exists with the reason "reason not valid", and no field of the entry holds a part of the invalid value

#### Scenario: invalid-reason-in-a-record
- **WHEN** the adapter gets a record whose reason holds a CR, an LF, U+2028, a bidirectional override, 501 code points or bytes that are not valid UTF-8
- **THEN** the adapter returns an error that wraps `audit.ErrInvalidReason` and writes no entry

### Requirement: failed-append-is-an-error

When the audit store cannot write the entry of a record, the adapter SHALL return an error, never nil, and SHALL leave no entry of the record.

#### Scenario: append-fails
- **WHEN** the append of the entry of an allowed record fails in the store
- **THEN** the adapter returns an error and no entry of the record exists

#### Scenario: denial-append-fails
- **WHEN** the append of a denial entry fails in the store
- **THEN** the adapter returns an error and no entry of the record exists

### Requirement: reveal-entry-is-atomic

When the adapter records a tool call with `RevealCount` above 0, it SHALL write the tool entry and the reveal entry in one transaction, or neither of them.

#### Scenario: both-entries
- **WHEN** the adapter records an allowed secret read with `RevealCount` 2
- **THEN** one tool entry and one reveal entry exist, with consecutive sequence numbers in one scope

#### Scenario: reveal-append-fails
- **WHEN** the append of the reveal entry fails
- **THEN** the adapter returns an error, and neither the tool entry nor the reveal entry exists

### Requirement: multi-appender-is-atomic

The `audit.MultiAppender` port SHALL append N entries atomically: in one transaction, under the namespace fence for `AppendAll`, with consecutive sequence numbers in one scope. On any error, it SHALL append none of them. The SQLite and the PostgreSQL store SHALL each pass its conformance rows.

#### Scenario: all-or-none
- **WHEN** a store fault stops the last of N entries
- **THEN** the call returns an error and none of the N entries exists

#### Scenario: fence-refusal
- **WHEN** `AppendAll` gets a stale fence
- **THEN** the call returns an error that wraps `namespace.ErrFenced` and no entry exists

#### Scenario: one-invalid-entry-refuses-all
- **WHEN** one of N entries fails validation
- **THEN** the call returns `ErrInvalidEntry` and none of the N entries exists

### Requirement: outcome-entry-links-the-step

When the adapter records the outcome of an allowed step, it SHALL write one outcome entry with `Entry.Outcome` `success` or `failure`, the fixed cause of a failure in `Entry.Reason`, and one change with the key `stepEntry` that holds the sequence number of the first entry of the step. On an error, it SHALL return the error, SHALL write no outcome entry, and SHALL leave the first entry.

#### Scenario: outcome-done
- **WHEN** the adapter records the outcome `success` for the step ID that `RecordToolCall` returned
- **THEN** one outcome entry exists with `Entry.Outcome` `success` and the change `stepEntry` that names the first entry

#### Scenario: outcome-write-fails
- **WHEN** the append of the outcome entry fails in the store
- **THEN** the adapter returns an error, no outcome entry exists, and the first entry of the step still exists

### Requirement: denial-keeps-call-reason

When the cause of a denial is not "reason not valid" and `audit.ValidateReason` accepts the reason of the call, the denial entry SHALL hold that reason in the change `callReason` of `Entry.Changes`. Otherwise it SHALL hold no `callReason`.

#### Scenario: denial-keeps-valid-call-reason
- **WHEN** the adapter records a refused call with the cause "unknown approval" and a valid reason
- **THEN** the denial entry holds the cause in `Entry.Reason` and the reason in the change `callReason`

#### Scenario: hostile-reason-has-no-call-reason
- **WHEN** the adapter records the refusal of a call whose reason `audit.ValidateReason` refuses
- **THEN** the denial entry holds no `callReason`, its `Entry.Reason` is "reason not valid", and no field holds a part of the value

### Requirement: outcome-binds-to-its-step

The adapter SHALL write an outcome only for an allowed agent tool entry whose scope is the namespace of the fence and whose run, session and tool are those of the outcome. Otherwise it SHALL return `audit.ErrEntryNotFound`, the same sentinel as for an unknown step, and SHALL write no entry in any scope.

#### Scenario: outcome-of-another-run
- **WHEN** the adapter records an outcome for an agent step of another namespace, an agent step of another run in the same namespace, or a non-agent entry
- **THEN** the adapter returns an error that wraps `audit.ErrEntryNotFound`, and no entry is written in any scope

### Requirement: step-has-one-outcome

A step SHALL have at most one outcome. The store SHALL refuse a second outcome with `audit.ErrOutcomeExists` in the same transaction as the append, under the audit lock of the scope. A unique index on the scope and the step entry SHALL also refuse it, at any isolation level. Only `AppendOutcome` and `AppendServerOutcome` SHALL write a change with the key `stepEntry`. Every other append SHALL refuse it with `ErrInvalidEntry` and SHALL write nothing.

#### Scenario: second-outcome
- **WHEN** the adapter records a second outcome for a step, with the same or the other outcome, or two calls record an outcome at the same time
- **THEN** exactly one outcome entry of the step exists, and each refused call returns an error that wraps `audit.ErrOutcomeExists`

#### Scenario: step-entry-through-append
- **WHEN** a caller gives an entry with a `stepEntry` change to `Append`, `AppendServer`, `AppendAll` or `AppendServerAll`, on the SQLite or the PostgreSQL store
- **THEN** the call returns `ErrInvalidEntry` and no entry is written

### Requirement: step-entry-value-is-valid

`audit.Entry.Validate` SHALL refuse a change with the key `stepEntry` with `ErrInvalidEntry` unless its new value is a positive integer and it has no old value.

#### Scenario: step-entry-value-not-valid
- **WHEN** an outcome entry holds a `stepEntry` value of `0`, `-1`, `01` or `x`, or a `stepEntry` change with an old value
- **THEN** the store returns `ErrInvalidEntry` and writes no entry

### Requirement: restore-checks-step-entry

A restore SHALL derive the `step_entry` column of each staged audit entry from its hashed `stepEntry` change. It SHALL refuse the restore with `backup.ErrCorrupt` when the column and the change differ, or when only one of them is set. It SHALL also refuse with `backup.ErrCorrupt` a `changes` text that does not decode, and a `stepEntry` value that is not a positive base-10 integer. The refusal SHALL come before the swap and SHALL write nothing to the live tables.

#### Scenario: restore-step-entry-mismatch
- **WHEN** a restored SQLite or PostgreSQL backup holds an audit entry whose `step_entry` column differs from its `stepEntry` change
- **THEN** the restore fails with `backup.ErrCorrupt`, writes nothing to the live tables, and its refusal is audited

#### Scenario: restore-step-entry-without-change
- **WHEN** a restored SQLite or PostgreSQL backup holds an audit entry with a `step_entry` column and no `stepEntry` change
- **THEN** the restore fails with `backup.ErrCorrupt`, writes nothing to the live tables, and its refusal is audited

#### Scenario: restore-change-without-step-entry
- **WHEN** a restored SQLite or PostgreSQL backup holds an audit entry with a `stepEntry` change and a NULL `step_entry` column
- **THEN** the restore fails with `backup.ErrCorrupt`, writes nothing to the live tables, and its refusal is audited

#### Scenario: restore-changes-not-decoded
- **WHEN** a restored SQLite or PostgreSQL backup holds an audit entry whose `changes` text does not decode
- **THEN** the restore fails with `backup.ErrCorrupt`, writes nothing to the live tables, and its refusal is audited

#### Scenario: restore-step-entry-value-not-valid
- **WHEN** a restored SQLite or PostgreSQL backup holds an audit entry whose `stepEntry` value is not a positive base-10 integer
- **THEN** the restore fails with `backup.ErrCorrupt`, writes nothing to the live tables, and its refusal is audited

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

When a caller lists entries or checks the chain while the database is unavailable, the server SHALL answer 503 with `Retry-After: 5` and `namespace.unavailable`, the answer of every API to a database gap.

#### Scenario: read-during-a-gap
- **WHEN** the database is unavailable
- **THEN** the server answers 503 with `Retry-After: 5` and `namespace.unavailable`

### Requirement: write-in-a-database-gap-answers-unavailable

When the audit store cannot write an entry of a record because the database is unavailable, the adapter SHALL return an error that wraps `namespace.ErrUnavailable`, and the server SHALL answer 503 with `Retry-After: 5` and `namespace.unavailable`, not `audit.entry-write-unavailable`.

#### Scenario: write-during-a-gap
- **WHEN** the append of the entry of an allowed record, of a denied record or of a reveal entry fails because the database is unavailable
- **THEN** the adapter returns an error that wraps `namespace.ErrUnavailable`, no entry of the record exists, and the answer is 503 with `Retry-After: 5` and `namespace.unavailable`

#### Scenario: write-gap-wins-over-the-class-of-the-domain
- **WHEN** the error of the failed write wraps both `namespace.ErrUnavailable` and `audit.ErrInvalidEntry`, and the class of the domain maps every error to `audit.entry-write-unavailable`
- **THEN** the answer is 503 with `Retry-After: 5` and `namespace.unavailable`

### Requirement: installation-scope-steps-are-audited

When the adapter records a tool call on an object with no namespace, it SHALL write the entry in the installation scope chain.

#### Scenario: installation-step
- **WHEN** the adapter records a tool call whose namespace is the installation scope
- **THEN** one entry exists in the installation scope chain with the block and the reason
