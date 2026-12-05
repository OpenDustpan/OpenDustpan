## ADDED Requirements

### Requirement: Disable notice

After the disable of a break-glass account is stored, the server SHALL append one notification of type `break-glass.disabled` for the administrators. Its severity SHALL be warning, and its outbox SHALL be the outbox of the server scope. The notification SHALL name the stable ID of the account, the actor and the number of working break-glass accounts that stay. Its summary SHALL hold only these IDs, the actor kind and the count.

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

#### Scenario: Startup with no notification outbox

- **WHEN** the server starts with no notification outbox
- **THEN** the server writes one Warn log line at startup

#### Scenario: Server with no notification outbox

- **WHEN** the server has no notification outbox
- **AND** an administrator disables one of two working break-glass accounts
- **THEN** the answer is 500
- **AND** the account stays enabled
- **AND** one audit entry of outcome failure exists with the action `server:manage-principals` and the reason `principal.break-glass-notice-unavailable`

#### Scenario: Read of the target fails

- **WHEN** the read of the target principal fails before the disable
- **THEN** the disable is not stored
- **AND** one audit entry of outcome failure exists

#### Scenario: Unknown kind of the target

- **WHEN** the stored kind of the target principal is not a known kind
- **THEN** the answer is 500
- **AND** the disable is not stored
- **AND** one audit entry of outcome failure exists with the reason `principal.invalid`

### Requirement: Disable notice checks the account

The notice service SHALL read the account by its stable ID. It SHALL refuse the notice when the account is not a break-glass account, when the account is still enabled, or when the read fails.

#### Scenario: Not a break-glass account

- **WHEN** the notice service gets the ID of a principal that is not a break-glass account
- **THEN** it appends no notification
- **AND** it returns an error
- **AND** one audit entry of outcome failure exists with the reason `principal.break-glass-notice-refused`

#### Scenario: Account still enabled

- **WHEN** the notice service gets the ID of a break-glass account that is still enabled
- **THEN** it appends no notification
- **AND** one audit entry of outcome failure exists with the reason `principal.break-glass-notice-refused`

#### Scenario: Read failure

- **WHEN** the read of the account by the notice service fails
- **THEN** it appends no notification
- **AND** one audit entry of outcome failure exists with the reason `principal.break-glass-notice-failed`
- **AND** one Warn log line names the account ID and the cause

### Requirement: Disable notice audited

The server SHALL write one audit entry with the action `principal:break-glass-disable-notice` for each notice. It SHALL write one entry of outcome failure when the notice cannot be stored.

#### Scenario: Notice stored

- **WHEN** the notice is stored
- **THEN** one audit entry of outcome success names the account and the actor

#### Scenario: Outbox failure

- **WHEN** the outbox refuses the notice
- **THEN** the disable stays stored
- **AND** the caller gets an error
- **AND** one audit entry of outcome failure exists with the reason `principal.break-glass-notice-failed`
- **AND** one Warn log line names the account ID and the cause
