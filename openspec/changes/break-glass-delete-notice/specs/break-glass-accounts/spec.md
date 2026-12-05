## ADDED Requirements

### Requirement: Delete notice

When the delete of a break-glass account is stored, the server SHALL append one notification of type `break-glass.deleted` in the transaction of the delete. Its recipients, scopes, attributes and summary SHALL follow the rules of the disable notice. Only the delete with notice and the restore replay SHALL delete a break-glass account.

#### Scenario: Delete of one of two working accounts

- **WHEN** an administrator deletes one of two working break-glass accounts of the installation
- **THEN** one notification of type `break-glass.deleted` exists for the administrators of the installation
- **AND** its attribute `working.remaining` is 1

#### Scenario: Delete of a namespace account

- **WHEN** an administrator deletes one of two working break-glass accounts of a namespace
- **THEN** one notification of type `break-glass.deleted` exists in the outbox of that namespace for its administrators
- **AND** one exists in the outbox of the server scope for the administrators of the installation
- **AND** each names the namespace ID

#### Scenario: Outbox failure

- **WHEN** the append of the notice fails
- **THEN** the delete is not stored
- **AND** the answer is 500 with the code `principal.break-glass-notice-failed`

#### Scenario: Plain delete through the store

- **WHEN** a caller deletes a break-glass account through the plain delete of the store
- **THEN** the store returns `ErrBreakGlassNeedsNotice`
- **AND** nothing is stored

#### Scenario: Restore replay of a delete

- **WHEN** a restore replays the delete of a break-glass account from maintenance mode
- **THEN** the restored outbox holds exactly one `break-glass.deleted` notice for that account
- **AND** its actor is `restore-replay`, with no subject
- **AND** its attributes `restore.id` and `journal.id` name the restore operation and the journal entry of the delete
- **AND** the replay audit entry has the changes `restore.id` and `journal.id` with the same values
