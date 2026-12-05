## ADDED Requirements

### Requirement: Disable notice

When the disable of a break-glass account is stored, the server SHALL append one notification of type `break-glass.disabled` for the administrators. Its severity SHALL be warning, and its outbox SHALL be the outbox of the server scope. The notification SHALL name the stable ID of the account and the stable principal ID of the actor. It SHALL name the number of working break-glass accounts that stay. Its summary SHALL hold only the account ID, the actor kind and the actor ID.

#### Scenario: Disable of one of two working accounts

- **WHEN** an administrator disables one of two working break-glass accounts
- **THEN** one notification of type `break-glass.disabled` exists for the administrators
- **AND** its attribute `working.remaining` is 1

#### Scenario: Refused disable

- **WHEN** the disable is refused because it would leave no working break-glass account
- **THEN** no notification is appended

#### Scenario: Account that is not a break-glass account

- **WHEN** an administrator disables a principal that is not a break-glass account
- **THEN** no notification of type `break-glass.disabled` is appended

#### Scenario: Summary holds no display name

- **WHEN** the display name of the disabled account holds a CR, an LF or markup
- **THEN** the summary of the notification holds no part of the display name
- **AND** the summary holds the stable ID of the account

#### Scenario: Actor named by stable ID

- **WHEN** the subject of the actor holds markup
- **THEN** the attribute `actor.id` is the stable principal ID of the actor
- **AND** the summary holds no part of the subject

#### Scenario: Read of the target fails

- **WHEN** the read of the target principal fails before the disable
- **THEN** the disable is not stored
- **AND** one audit entry of outcome failure exists

#### Scenario: Unknown kind of the target

- **WHEN** the stored kind of the target principal is not a known kind
- **THEN** the answer is 500
- **AND** the disable is not stored
- **AND** one audit entry of outcome failure exists with the reason `principal.invalid`

### Requirement: Disable and notice commit together

The principal store SHALL write the disable of a break-glass account, its audit entry and its notice in one transaction. When one of these writes fails, the store SHALL store none of them.

#### Scenario: Outbox failure

- **WHEN** the append of the notice to the outbox fails
- **THEN** the disable is not stored
- **AND** the account stays enabled
- **AND** no audit entry of the disable is stored
- **AND** the answer is 500 with the code `principal.break-glass-notice-failed`
- **AND** one audit entry of outcome failure exists with the reason `principal.break-glass-notice-failed`
- **AND** one Warn log line names the account ID and the cause

#### Scenario: Audit entry names the notice

- **WHEN** an administrator disables one of two working break-glass accounts
- **THEN** the stored audit entry of the disable holds the change `notice.type` with the value `break-glass.disabled`
- **AND** it holds the change `notice.dedupe-key` with the dedupe key of the notice
- **AND** it holds the change `working.remaining` with the value 1

#### Scenario: Disable failure

- **WHEN** the disable write or its audit entry fails
- **THEN** no notification is stored

#### Scenario: Dedupe key already held

- **WHEN** the outbox already holds the dedupe key of the notice
- **THEN** the disable is not stored
- **AND** the answer is 500 with the code `principal.break-glass-notice-failed`

#### Scenario: Store without the transaction

- **WHEN** the principal store cannot write the disable and the notice in one transaction
- **AND** an administrator disables one of two working break-glass accounts
- **THEN** the answer is 500
- **AND** the account stays enabled
- **AND** one audit entry of outcome failure exists with the action `server:manage-principals` and the reason `principal.break-glass-notice-unavailable`

#### Scenario: Startup with a store without the transaction

- **WHEN** the server starts with a principal store that cannot write the disable and the notice in one transaction
- **THEN** the server writes one Warn log line at startup

### Requirement: Only the disable with notice disables a break-glass account

The principal service and the principal store SHALL refuse a disable of a break-glass account on every path except the disable with notice. Each layer SHALL refuse it alone, with the error `ErrBreakGlassNeedsNotice`.

#### Scenario: Plain disable through the service

- **WHEN** a caller disables a break-glass account through the plain disable of the principal service
- **THEN** the service returns `ErrBreakGlassNeedsNotice`
- **AND** the store write is not called

#### Scenario: Plain disable through the store

- **WHEN** a caller disables one of two working break-glass accounts through the plain disable of the store
- **THEN** the store returns `ErrBreakGlassNeedsNotice`
- **AND** no disable, no audit entry and no notification are stored

#### Scenario: Disable from the sign-in service

- **WHEN** the sign-in service disables a principal that the store reads as a break-glass account
- **THEN** the store refuses the disable
- **AND** the account stays enabled

### Requirement: Disable notice checks the account

The principal service SHALL read the account by its stable ID before the store write. The service and the store SHALL each refuse the disable with notice when the account is not a break-glass account. The read of the store in the transaction SHALL decide.

#### Scenario: Not a break-glass account

- **WHEN** the principal service gets the ID of a principal that is not a break-glass account for a disable with notice
- **THEN** it stores no disable and no notification
- **AND** it returns an error that the handler maps to the code `principal.break-glass-notice-refused`

#### Scenario: Read failure

- **WHEN** the read of the account by the principal service fails
- **THEN** it stores no disable and no notification
- **AND** it returns the error of the read
