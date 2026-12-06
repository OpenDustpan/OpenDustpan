## ADDED Requirements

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
