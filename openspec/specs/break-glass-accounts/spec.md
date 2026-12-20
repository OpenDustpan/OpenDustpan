# break-glass-accounts Specification

## Purpose
A break-glass account recovers access when the normal sign-in fails. The server keeps the working break-glass accounts of a scope at or above a floor. It refuses a disable, a delete, a restore, a revoke of a grant, a removal of a member from a group, a deletion of a group, or a race, when the change leaves fewer working accounts than the floor. A refused change answers 409 with the live count and changes nothing. The server adds, lists, rotates and reports these accounts through the API, with a record of each change.

## Requirements

### Requirement: guard-last-enabled

If a disable or a delete leaves no enabled break-glass account, then the server SHALL refuse the change in its write statement and answer 409 with the code principal.no-working-break-glass.

#### Scenario: Disable of the last enabled account is refused
- **WHEN** a site administrator disables the last enabled break-glass account
- **THEN** the server answers 409 with principal.no-working-break-glass, keeps the account enabled and writes an audit entry for the refused change

#### Scenario: Delete of the last enabled account is refused
- **WHEN** a site administrator deletes the last enabled break-glass account
- **THEN** the server answers 409 with principal.no-working-break-glass and keeps the account

#### Scenario: Disable that leaves one enabled account passes
- **WHEN** a site administrator disables one of two enabled break-glass accounts
- **THEN** the server accepts the change, writes an audit entry and names the live count

#### Scenario: Disable in maintenance mode
- **WHEN** a site administrator disables one of two accounts in maintenance mode
- **THEN** the server accepts the change

### Requirement: refuse-bad-key

When an administrator adds or rotates the passkey of a break-glass account, the server SHALL refuse a public key that is not a COSE key of an algorithm that the passkey sign-in accepts, in the handler, in the port validation and in the service, and SHALL NOT count a refused key in the working count.

#### Scenario: Key that is not a COSE key
- **WHEN** an administrator adds a passkey whose public key is random bytes
- **THEN** the server answers 400, stores no account and no passkey, and writes an audit entry with outcome denied

#### Scenario: Key of an algorithm that the sign-in does not accept
- **WHEN** an administrator rotates a passkey with a COSE key of an algorithm that the sign-in does not accept
- **THEN** the server refuses the rotation, the old passkey stays working and the working count does not change

#### Scenario: Truncated key
- **WHEN** a request carries a truncated COSE key
- **THEN** the server refuses it in each layer, also when the other layers do not check the key

### Requirement: sweep-exempt

The inactivity sweep SHALL NOT disable a break-glass account, and SHALL write one audit record for each break-glass account that it skips.

#### Scenario: Sweep skips an inactive break-glass account
- **WHEN** the sweep runs and a break-glass account is inactive for longer than the period
- **THEN** the account stays enabled and the sweep writes one record of kind change with outcome success, in scope @server, with the principal reference of the account as object and the reason "break-glass account is exempt"

#### Scenario: Sweep with no break-glass account
- **WHEN** the sweep runs and no break-glass account is inactive
- **THEN** the sweep writes no exemption record

### Requirement: add-stores-account

When a site administrator adds a break-glass account with a fresh authentication, the server SHALL accept the add whatever the current count, and SHALL store the account, its first passkey and the audit entry in one transaction. The add stores no grant: the account counts as working once it holds a grant of site-administrator or account-administrator.

#### Scenario: Add creates a break-glass account that counts once it holds an administration grant
- **WHEN** no working account exists and an administrator adds one with a passkey
- **THEN** the server accepts the add and stores no grant, the account is not in the working count, and it counts once an administrator gives it a grant of site-administrator or account-administrator

#### Scenario: Add stores account and first passkey together
- **WHEN** an administrator adds a break-glass account with a passkey
- **THEN** the server stores the account, its first passkey and the audit entry in one transaction

#### Scenario: Failed passkey insert leaves no account
- **WHEN** an administrator adds a break-glass account and the insert of its first passkey fails
- **THEN** the transaction rolls back, the server stores no account and no audit entry, and the answer carries the error of the passkey insert

#### Scenario: Add without fresh step
- **WHEN** the add comes with a stale fresh step
- **THEN** the server answers 403 with mfa.fresh-step-required

### Requirement: report-count

When a site administrator reads the list of break-glass accounts, the server SHALL compute the live count of working paths at read time.

#### Scenario: Account disabled before the read
- **WHEN** an account is disabled and an administrator reads the list
- **THEN** the count excludes the account and the missing count rises

#### Scenario: Upgrade reports missing accounts
- **WHEN** an existing installation holds fewer than two working accounts
- **THEN** the list route reports the missing count and an administrator adds accounts without a new setup

### Requirement: guard-race

If two requests disable the last two enabled break-glass accounts together, then the server SHALL accept one request and refuse the other.

#### Scenario: Second request after the first commit
- **WHEN** two requests disable the last two accounts
- **THEN** one request succeeds and the other gets 409 with principal.no-working-break-glass

#### Scenario: Sign-in during a disable
- **WHEN** a break-glass sign-in runs while a disable runs
- **THEN** the sign-in takes no guard step and writes a whole session

### Requirement: restore-guard

If a restore lowers the count of working break-glass paths in the staged data of a scope below two, the server SHALL end the restore as failed in the swap transaction, with the code principal.no-working-break-glass, and keep the live data. A restore that does not lower the count is never refused (design decision 2).

#### Scenario: Old backup with one account
- **WHEN** the live data holds two working accounts and an operator restores a backup with one working account
- **THEN** the start route still answers 202, the restore ends in state failed with the code principal.no-working-break-glass, and the live data stays unchanged
- **AND** the audit log of the server holds a failure entry of the action server.restore that names the restore and says that it failed before the swap

#### Scenario: Restore that does not lower the count
- **WHEN** the live data holds one working account and an operator restores a backup with one working account
- **THEN** the server runs the swap

#### Scenario: Backup with two accounts
- **WHEN** an operator restores a backup with two working accounts
- **THEN** the server runs the swap

#### Scenario: Swap fails half way
- **WHEN** the swap fails after the check
- **THEN** the transaction rolls back and the live data stays

#### Scenario: Count of one namespace
- **WHEN** the NEW count `CountWorkingBreakGlassInNamespace` runs for a namespace and the break-glass principals of that namespace are fewer than two, while another namespace has more, and the restore lowers the count of that namespace
- **THEN** the count gives only the principals of the given namespace and the restore check refuses

### Requirement: fresh-step

If a guarded change of a break-glass account comes without a fresh authentication, then the server SHALL answer 403 before it runs the change.

#### Scenario: Stale step on rotation
- **WHEN** a site administrator rotates a credential with a stale fresh step
- **THEN** the server answers 403 with mfa.fresh-step-required and changes nothing

#### Scenario: Person with no factor
- **WHEN** a person with no enrolled factor starts a rotation
- **THEN** the server answers 403 with mfa.fresh-step-required and the text names `/api/dustpan/v1/me/passkeys/register/begin`

### Requirement: atomic-rotation

When a site administrator rotates the credential of a break-glass account, the server SHALL insert the new credential before it ends the old credential in one transaction.

#### Scenario: Rotation keeps one working credential
- **WHEN** a site administrator rotates the credential
- **THEN** the new credential signs in and no commit leaves the account without a working credential

#### Scenario: Failed insert keeps the old credential
- **WHEN** the insert of the new credential fails
- **THEN** the transaction rolls back and the old credential stays active

#### Scenario: Unknown or other account
- **WHEN** the id is unknown or names an account that is not a break-glass account
- **THEN** the server answers 404 with break-glass.not-found

#### Scenario: Parallel rotations
- **WHEN** two rotations of the same account run together
- **THEN** the second waits and then rotates the new credential

### Requirement: rotate-reach

When a caller rotates the credential of a break-glass account, the server SHALL refuse the rotation unless the caller holds every action that the person of the account holds.

#### Scenario: Caller with less power
- **WHEN** a caller that lacks one action of the person rotates the credential
- **THEN** the server answers 403 with local-user.outside-reach, the old credential stays active and one denial entry passkey.rotate-refused is written

#### Scenario: Denial entry cannot be written
- **WHEN** a caller that lacks one action of the person rotates the credential and the write of the denial entry fails
- **THEN** the server still refuses the rotation, the old credential stays active and no rotation transaction starts

#### Scenario: Caller with the full reach
- **WHEN** a caller that holds every action of the person rotates the credential with a fresh step
- **THEN** the rotation succeeds

### Requirement: floor-on-group-member-removal

If a removal of a member from a group lowers the count of working break-glass accounts of a scope and leaves fewer than two, then the server SHALL refuse the removal in its write transaction and answer 409 with the code principal.no-working-break-glass.

#### Scenario: Removal that leaves one working account is refused
- **WHEN** a site administrator removes a break-glass person from the group that gives the person the site administrator grant, and exactly two working break-glass accounts exist
- **THEN** the server answers 409 with principal.no-working-break-glass, keeps the membership and writes an audit entry for the refused change

#### Scenario: Removal that leaves two working accounts passes
- **WHEN** a site administrator removes a break-glass person from that group and three working break-glass accounts exist
- **THEN** the server accepts the removal and writes an audit entry

#### Scenario: Removal from a group with no admin-role grant
- **WHEN** one working account exists and a site administrator removes a break-glass person from a group that holds no admin-role grant
- **THEN** the server accepts the removal and runs no count

#### Scenario: Parallel removals
- **WHEN** three working break-glass accounts exist through one group and two removals of two of them run in parallel
- **THEN** at most one removal commits and the other answers 409 with principal.no-working-break-glass

### Requirement: floor-on-group-deletion

If a deletion of a group lowers the count of working break-glass accounts of a scope and leaves fewer than two, then the server SHALL refuse the deletion in its write transaction and answer 409 with the code principal.no-working-break-glass.

#### Scenario: Deletion that leaves one working account is refused
- **WHEN** a site administrator deletes the group that gives two of three break-glass accounts their grant
- **THEN** the server answers 409 with principal.no-working-break-glass, and the group, its memberships and its grants stay

#### Scenario: Deletion of a namespace admin group on the hosted service
- **WHEN** an administrator deletes a group that holds the role admin on namespace A and gives one of two break-glass principals of A that role
- **THEN** the server answers 409 with principal.no-working-break-glass and the count of another namespace is unchanged

### Requirement: group-floor-refusal-audited

Each refusal of a guarded group write SHALL write an audit entry in the same transaction as the check, and SHALL change no row of the write.

#### Scenario: Refusal writes one audit entry
- **WHEN** the server refuses a removal of a member or a deletion of a group
- **THEN** the audit log holds one entry with the action of the route and the object of the write, and the data is unchanged

### Requirement: floor-on-grant-revoke

If a revoke of an access grant lowers the count of working break-glass accounts and leaves fewer than two, then the server SHALL refuse the revoke in its write transaction and answer 409 with the code principal.no-working-break-glass.

#### Scenario: Revoke that leaves one working account is refused
- **WHEN** a site administrator revokes the grant that makes one of two working break-glass accounts work
- **THEN** the server answers 409 with principal.no-working-break-glass, keeps the grant and writes an audit entry for the refused change

#### Scenario: Revoke that leaves two working accounts passes
- **WHEN** a site administrator revokes the grant of one of three working break-glass accounts
- **THEN** the server accepts the revoke and writes an audit entry

#### Scenario: Revoke below the floor that does not lower the count
- **WHEN** one working account exists and a site administrator revokes a grant that does not make a break-glass account work
- **THEN** the server accepts the revoke

#### Scenario: Revoke of the role admin on the hosted service
- **WHEN** an administrator of a namespace revokes the role admin of one of two break-glass principals of that namespace
- **THEN** the server answers 409 with principal.no-working-break-glass and the count of another namespace is unchanged

### Requirement: floor-on-passkey-removal

The removal of a passkey SHALL NOT lower the count of working break-glass accounts. The server SHALL refuse the removal of the last live passkey of a break-glass account with ErrLastCredential in its write transaction, as on main, and answer 409 with the code local-user.last-credential. The passkey removal SHALL run no count of working break-glass accounts (lead, 2026-12-06).

#### Scenario: Removal of the last live passkey of a break-glass account is refused
- **WHEN** a person removes the only live passkey of a break-glass account and exactly two working accounts exist
- **THEN** the store returns ErrLastCredential, the server answers 409 with local-user.last-credential, the passkey stays, and the count of working break-glass accounts is still two

#### Scenario: Removal of a non-last passkey of a break-glass account
- **WHEN** a person removes one of two live passkeys of a break-glass account and exactly two working accounts exist
- **THEN** the server accepts the removal and the count of working break-glass accounts is still two

### Requirement: floor-refusal-audited

Each refusal of a guarded write SHALL write an audit entry in the same transaction as the check, and SHALL change no row of the write.

#### Scenario: Refusal writes one audit entry
- **WHEN** the server refuses a revoke
- **THEN** the audit log holds one entry with the action of the route and the object of the write, and the grant is unchanged

#### Scenario: Failed audit write
- **WHEN** the audit write of a guarded write fails
- **THEN** the server stores no change of the write

### Requirement: session-limit-read-fails-closed

When the server cannot read a valid limit of a break-glass session, it SHALL refuse each break-glass session and each break-glass sign-in, SHALL NOT use the default limit in place of the value, and SHALL write one ERROR log line for each failed read. The audit entries of the failed reads SHALL go through a denial limiter: the first failed read of a window writes one audit entry, and the next entry carries the count of the later failed reads of that window.

#### Scenario: Reader error refuses the session
- **WHEN** a break-glass session authenticates and the read of `session.breakGlassMaxLength` fails
- **THEN** the server refuses the session with 401, writes one ERROR log line, and, for the first failed read of a window, writes one audit entry in the scope `@server` with the action `session:break-glass-limit-unread`, the object `setting:session.breakGlassMaxLength`, the kind `security` and the outcome `failure`

#### Scenario: Repeated failed reads
- **WHEN** a break-glass session sends 100 requests in one window while the limit cannot be read
- **THEN** the server refuses each request and writes 100 ERROR log lines, writes one audit entry for the window, and the next entry of the failed reads gives the count of the other 99

#### Scenario: Value outside the bounds refuses the session
- **WHEN** the reader answers a value below 5 minutes, above 12 hours or not in whole seconds
- **THEN** the server refuses the session and writes the same records

#### Scenario: Sign-in with an unread limit
- **WHEN** a break-glass account signs in with a passkey and the limit cannot be read
- **THEN** the server answers 503 with the code `break-glass.limit-unavailable` and sets no session cookie

#### Scenario: Other people are not refused
- **WHEN** the limit cannot be read and a person who is not a break-glass account uses a session
- **THEN** the server does not read the limit and does not refuse the session

### Requirement: Delete notice

When the delete of a break-glass account is stored, the server SHALL append one notification of type `break-glass.deleted` in the transaction of the delete. Its recipients, scopes, attributes and summary SHALL follow the rules of the disable notice. Only the two delete-with-notice methods SHALL delete a break-glass account. For an account of a namespace, the store SHALL check the fence in the transaction of the delete.

#### Scenario: Delete of one of two working accounts

- **WHEN** an administrator deletes one of two working break-glass accounts of the installation
- **THEN** one notification of type `break-glass.deleted` exists for the administrators of the installation
- **AND** its attribute `working.remaining` is 1

#### Scenario: Delete of a disabled account

- **WHEN** an administrator deletes a disabled break-glass account, and two working accounts stay
- **THEN** one notification of type `break-glass.deleted` exists for the administrators of the installation
- **AND** its attribute `working.remaining` is 2, the same value as before the delete

#### Scenario: Delete of a namespace account

- **WHEN** an administrator deletes one of two working break-glass accounts of a namespace
- **THEN** one notification of type `break-glass.deleted` exists in the outbox of that namespace for its administrators
- **AND** one exists in the outbox of the server scope for the administrators of the installation
- **AND** each names the namespace ID

#### Scenario: Stale fence

- **WHEN** the delete of a namespace account carries a stale fence
- **THEN** the store returns `namespace.ErrFenced`
- **AND** no delete, no audit entry of the delete and no notice is stored

#### Scenario: Outbox failure

- **WHEN** the append of the notice fails
- **THEN** the delete is not stored
- **AND** the answer is 500 with the code `principal.break-glass-notice-failed`

#### Scenario: Plain delete through the store

- **WHEN** a caller deletes a break-glass account through `Store.DeletePrincipal` or `Store.DeleteNamespacePrincipal`
- **THEN** the store returns `ErrBreakGlassNeedsNotice`
- **AND** nothing is stored

#### Scenario: Plain delete through the service

- **WHEN** the store gives the service a break-glass record for `DeletePrincipal` or `DeleteNamespacePrincipal`
- **THEN** the service returns `ErrBreakGlassNeedsNotice`
- **AND** it calls no delete of the store

### Requirement: Delete refused in maintenance mode

In maintenance mode, the server SHALL refuse the delete of a break-glass account with `maintenance.ErrInMaintenance`. It SHALL store no delete, no notice and no journal entry. It SHALL write one failure audit entry with the reason `maintenance.in-maintenance`. If that write fails, the server SHALL log the failure.

#### Scenario: Delete in maintenance mode

- **WHEN** an administrator deletes a break-glass account while the installation is in maintenance mode
- **THEN** the answer is 503 with the code `maintenance.in-maintenance`
- **AND** the account, the outbox and the revocation journal do not change
- **AND** the audit log holds one failure entry of the delete, with the reason `maintenance.in-maintenance`

#### Scenario: Store refusal in maintenance mode

- **WHEN** a caller calls `DeleteBreakGlassWithNotice` or `DeleteNamespaceBreakGlassWithNotice` while the installation is in maintenance mode
- **THEN** the store returns `maintenance.ErrInMaintenance`
- **AND** nothing is stored

#### Scenario: Service in maintenance mode

- **WHEN** the store returns `maintenance.ErrInMaintenance` to `DeleteBreakGlass`
- **THEN** the service returns that error
- **AND** it calls no other delete and no disable

### Requirement: Reason of a failure entry

`refusalReason` SHALL map `namespace.ErrFenced` to the reason `namespace.fenced` on every caller, so every failure entry names its reason (lead, 2026-12-06). The failure entry of a refused delete of a break-glass account, on the installation route and on the namespace route, SHALL name `maintenance.in-maintenance` or `namespace.fenced` when the matching error refused it.

#### Scenario: Stale fence through the namespace route

- **WHEN** an administrator deletes a break-glass account through the route of its namespace, and the store returns `namespace.ErrFenced`
- **THEN** the answer is 409 with the code `namespace.fenced`
- **AND** the audit log holds one failure entry of the delete, with the reason `namespace.fenced`

### Requirement: Namespace route and parallel writes

The delete through the route of a namespace SHALL refuse a break-glass account of another namespace, and SHALL store nothing. A parallel disable and delete SHALL leave at least one working break-glass account.

#### Scenario: Account of another namespace

- **WHEN** an administrator deletes a break-glass account of namespace B through the route of namespace A
- **THEN** the service returns ErrNotFound and the answer is 404
- **AND** no delete, no notice and no audit entry of the delete is stored
- **AND** the audit log holds one failure entry of the delete

#### Scenario: Parallel disable and delete

- **WHEN** a disable and a delete of the two working break-glass accounts of a namespace run in parallel
- **THEN** at least one working break-glass account of the namespace stays

