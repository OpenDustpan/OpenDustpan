# dusty-principal Specification

## Purpose
Dusty is the built-in agent of the server. This capability covers the principal of the kind `agent` with the reserved subject `dusty`, its agent record, its sponsors and the ceiling grants that the model connect writes. It does not cover the connection document or the route that starts the connect.

## Requirements

### Requirement: dusty-is-an-agent-principal

The server SHALL make one agent principal with the subject `dusty` in one transaction of the store port, with the connecting administrator as its creator and first sponsor.

#### Scenario: first connect makes Dusty
- **WHEN** an administrator with `server:manage-agent` connects a model and no record with the subject `dusty` exists
- **THEN** the store writes one principal of the kind `agent` with the subject `dusty`, one sponsor that is the administrator, the creator that is the administrator, the ceiling grants, and one audit entry for each write

#### Scenario: second connect makes no second record
- **WHEN** the administrator connects a model again
- **THEN** the server writes no row of the record, the sponsors or the grants, and appends one audit entry that says the connect changed nothing

#### Scenario: failure rolls back
- **WHEN** one write of ConnectModel fails
- **THEN** the server stores none of the writes of ConnectModel, because the store port writes them in one transaction

### Requirement: agent-record-sponsors

The server SHALL store 1 to 5 sponsors for each agent record, each a person that is not disabled, and SHALL refuse any other list.

#### Scenario: sponsors refused
- **WHEN** a request gives no sponsor, six sponsors, a repeated sponsor, a service principal or a disabled person
- **THEN** the service refuses it with `principal.ErrAgentSponsorInvalid` and stores no row; the error code `agent.sponsor-invalid` is in the catalog for the route that a later change adds

### Requirement: dusty-ceiling-grants

The server SHALL store the ceiling grants of Dusty at connect: the role `agent-tools-read` on the installation and the role `agent-tools` on each namespace that the administrator lists, each with the administrator as creator.

#### Scenario: no namespace listed
- **WHEN** the administrator lists no namespace
- **THEN** the server stores the grant on the installation only

### Requirement: agent-has-no-sign-in

The server SHALL refuse a password, a passkey, a console session, a sign-in source other than local, a group membership, a protected role and the break-glass mark for a principal of the kind `agent`. Each refusal is at the place where the thing attaches to a principal ID: a password at the local user store, a passkey at the passkey store, a console session at the session store, a sign-in source at `Principal.Validate`.

#### Scenario: password refused
- **WHEN** a request creates a local user for a principal of the kind `agent`
- **THEN** the local user store refuses it with `principal.ErrNotFound` and stores no row

#### Scenario: passkey refused
- **WHEN** a request adds a passkey for a principal of the kind `agent`
- **THEN** the passkey store refuses it with `mfa.ErrInvalid`, which wraps `principal.ErrNotFound`, and stores no row and no audit entry

#### Scenario: console session refused
- **WHEN** a sign-in creates a console session for a principal of the kind `agent`
- **THEN** the session store refuses it with `session.ErrPrincipalNotFound` and stores no row

#### Scenario: sign-in source refused
- **WHEN** a principal of the kind `agent` has a source other than `local`
- **THEN** `Principal.Validate` refuses it with `principal.ErrInvalid`

#### Scenario: no MFA factor attaches
- **WHEN** an MFA factor is to attach to a principal of the kind `agent` on main
- **THEN** no MFA factor can attach to the agent: the TOTP factor, the recovery codes and the pending sign-in have a port and no adapter and no table, so no store path takes any principal ID for them

#### Scenario: group membership refused
- **WHEN** a request adds Dusty to a group
- **THEN** the server refuses it and changes no row

### Requirement: agent-created-by-connect-only

The server SHALL make an agent record only through the model connect request.

#### Scenario: create route refuses
- **WHEN** a caller sends `POST /api/server/principals` with the kind `agent`
- **THEN** the server answers 400 `principal.invalid` and stores no row

### Requirement: restore-keeps-agent-record-with-principal

The server SHALL back up and restore the agent record and the sponsors together with the principal of the kind `agent`, only in a restore that replaces access, and SHALL refuse a backup in which the three do not match.

#### Scenario: restore replaces access
- **WHEN** a caller with server:restore-access restores a backup that has an agent principal
- **THEN** the agent principal, its record and its sponsors come from the backup, and no record or sponsor stays without its principal

#### Scenario: restore without the access action
- **WHEN** a caller without server:restore-access restores a backup
- **THEN** the current agent principal, record and sponsors stay unchanged

#### Scenario: backup that does not match
- **WHEN** a backup has an agent record without its principal, an agent principal without its record, or a record with 0 or 6 sponsors
- **THEN** the restore is refused and changes no row

### Requirement: ceiling-grants-need-read-access

The agent list SHALL answer a ceiling grant of an agent only to a caller that holds `server:read-access` on the installation for a grant on the installation, or `namespace:read-access` on the namespace for a grant on a namespace. An error of the authorizer SHALL answer the error and no row.

#### Scenario: caller without read-access
- **WHEN** a caller with `server:read-principals` and without `server:read-access` lists the principals of the kind `agent`
- **THEN** the record of Dusty has its sponsors and its creator, and no ceiling grant on the installation

#### Scenario: authorizer that fails
- **WHEN** the authorizer cannot decide the read of a ceiling grant
- **THEN** the list answers the error and no row
