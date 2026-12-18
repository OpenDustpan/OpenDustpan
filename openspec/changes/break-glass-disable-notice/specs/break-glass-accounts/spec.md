## ADDED Requirements

### Requirement: Disable notice

When the disable of a break-glass account is stored, the server SHALL append one notification of type `break-glass.disabled` for the administrators of the installation. Its severity SHALL be warning, and its outbox SHALL be the outbox of the server scope. The notification SHALL name the stable ID of the account and the stable principal ID of the actor. It SHALL name the number of working break-glass accounts that stay. Its summary SHALL hold only the account ID, the actor kind and the actor ID.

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

#### Scenario: Automatic expiry disables an account

- **WHEN** a scheduled sweep, a host sweep or use after expiry disables a break-glass account
- **THEN** the notice names the service principal of the housekeeping purpose `temp-admin-expiry` by stable ID
- **AND** the audit entry keeps the original subject
- **AND** a retry of the completed expiry produces no second notice

#### Scenario: Expiry cannot store the notice

- **WHEN** the append fails during expiry
- **THEN** the transaction rolls back and the expired credential stays denied

#### Scenario: Restore replays expiry

- **WHEN** replay of `RevokedTempAdmin` disables a break-glass account
- **THEN** the notice uses the restore actor, restore ID, journal ID and original dedupe key
- **AND** ending a temporary record alone produces no notice

#### Scenario: Bootstrap token as the actor

- **WHEN** the caller is an administrator with an empty kind, no token ID and no stored record
- **THEN** the attributes `actor.kind` and `actor.id` are `bootstrap-token`

#### Scenario: Empty kind that is not the bootstrap token

- **WHEN** the caller has an empty kind and is not an administrator, or has a token ID, or has a stored record
- **THEN** the disable is not stored
- **AND** the service returns `ErrBreakGlassActorRefused`

#### Scenario: Actor with a deleted record

- **WHEN** the caller has a known kind and its record is deleted
- **THEN** the disable is not stored
- **AND** the service returns `ErrBreakGlassActorRefused`

#### Scenario: Read of the target fails

- **WHEN** the read of the target principal fails before the disable
- **THEN** the disable is not stored
- **AND** one audit entry of outcome failure exists

#### Scenario: Unknown kind of the target

- **WHEN** the stored kind of the target principal is not a known kind
- **THEN** the answer is 500
- **AND** the disable is not stored
- **AND** one audit entry of outcome failure exists with the reason `principal.invalid`

### Requirement: Disable notice of a namespace account

For a break-glass account of a namespace, the server SHALL count the working break-glass accounts of that namespace. It SHALL append the notification in the outbox of the server scope and in the outbox of that namespace, with the same dedupe key. Each notification SHALL name the namespace ID.

#### Scenario: Disable of a namespace account

- **WHEN** an administrator disables one of two working break-glass accounts of a namespace
- **THEN** one notification of type `break-glass.disabled` exists in the outbox of that namespace for its administrators
- **AND** one exists in the outbox of the server scope for the administrators of the installation
- **AND** each has the attribute `namespace.id` with the ID of the namespace
- **AND** each has the attribute `working.remaining` with the working count of that namespace

#### Scenario: Floor of a namespace account

- **WHEN** an administrator disables the last working break-glass account of a namespace
- **THEN** the disable is refused with `ErrNoWorkingBreakGlass`
- **AND** no notification is appended

#### Scenario: Namespace row missing at the disable

- **WHEN** the namespace row of a break-glass account of a namespace does not exist
- **AND** an administrator disables that account
- **THEN** the disable fails with an error that wraps `ErrBreakGlassNoticeFailed` and `namespace.ErrNotFound`
- **AND** the error does not wrap `notify.ErrInvalid`
- **AND** the account stays enabled
- **AND** no notification of type `break-glass.disabled` is stored in any scope
- **AND** no audit entry of the disable is stored

#### Scenario: Namespace row missing at the restore replay

- **WHEN** a backup holds two working break-glass accounts of a namespace
- **AND** an administrator disables one of them with its notice in maintenance mode
- **AND** the staged data of a restore of that backup has no row for the namespace
- **AND** the restore applies the staged data with `ApplyRestoreArea` and a real restore ID
- **THEN** `ApplyRestoreArea` returns an error that wraps `ErrBreakGlassNoticeFailed` and `namespace.ErrNotFound`, and not `notify.ErrInvalid`
- **AND** the restore rolls back
- **AND** the live outbox and the live principals do not change
- **AND** no replay notification and no replay audit entry is stored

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

#### Scenario: Disable in maintenance mode

- **WHEN** an administrator disables one of two working break-glass accounts in maintenance mode
- **THEN** the disable, its audit entry and one notification of type `break-glass.disabled` are stored

#### Scenario: Startup with a store without the transaction

- **WHEN** the server starts with a principal store that cannot write the disable and the notice in one transaction
- **THEN** the server writes one Warn log line at startup

### Requirement: Only the disable with notice disables a break-glass account

The principal service and the principal store SHALL refuse a disable of a break-glass account on every path except the disable with notice and the restore replay. Each layer SHALL refuse it alone, with the error `ErrBreakGlassNeedsNotice`. When the restore replay disables a break-glass account, it SHALL append the notice in the replay transaction, with the dedupe key of the original disable.

#### Scenario: Restore replay of a disable

- **WHEN** an administrator disables a break-glass account in maintenance mode
- **AND** a restore replays the disable
- **THEN** the restored outbox holds exactly one notification of type `break-glass.disabled` for that account
- **AND** its attribute `working.remaining` is the working count after the replay
- **AND** its attributes `restore.id` and `journal.id` name the restore operation and the journal entry of the disable
- **AND** the replay audit entry has the changes `restore.id` and `journal.id` with the same values

#### Scenario: Restore replay of a disable of a namespace account

- **WHEN** an administrator disables one of two working break-glass accounts of a namespace in maintenance mode
- **AND** a restore replays the disable
- **THEN** the restored outbox of the server scope holds exactly one notification of type `break-glass.disabled` for that account
- **AND** the restored outbox of that namespace holds exactly one, with the scope ID of that namespace
- **AND** each of the two notices has the attributes `restore.id`, `journal.id` and `namespace.id`

#### Scenario: Restore replay without a restore ID

- **WHEN** the replay changes a break-glass row and the swap gives an empty restore ID
- **THEN** the replay fails and the swap rolls back
- **AND** no notice and no replay audit entry is stored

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
