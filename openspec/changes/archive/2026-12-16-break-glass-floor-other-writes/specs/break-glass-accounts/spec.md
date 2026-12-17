## ADDED Requirements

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
