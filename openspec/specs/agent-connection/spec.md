# agent-connection Specification

## Purpose
The agent connection tells the server which model provider Dusty uses and how to reach it. This capability covers the stored connection document, the secret items that it refers to, the egress allowlist for the model URL, and the routes that read them and manage the secrets.

## Requirements

### Requirement: The connection document is validated at the boundary
The server SHALL accept a model connection document only when it is valid JSON of at most 32 KiB, has `version` 1, has no unknown field, and has no control character in a string. The server SHALL refuse the format `responses` with the NEW error `ErrFormatNotSupported`.

#### Scenario: A document with an unknown field
- **WHEN** a document has a field that the table does not list
- **THEN** the parse fails and no document is stored

#### Scenario: A document above the size limit
- **WHEN** a document has more than 32 KiB
- **THEN** the parse fails before the JSON decoder reads it

#### Scenario: The format responses
- **WHEN** a document has `format` `responses`
- **THEN** the parse fails with `ErrFormatNotSupported`

### Requirement: The connection has no default
The server SHALL NOT provide a default model, provider, base URL or credential.

#### Scenario: A new installation
- **WHEN** no operator wrote a connection
- **THEN** `GET /api/agent/connection` answers 404 with the code `agent-connection.not-connected`

### Requirement: A credential is a secret item
The server SHALL keep each credential as a sealed secret item of the scope `@server`. The document SHALL hold a reference only. No route SHALL answer a value.

#### Scenario: A plain value in a header
- **WHEN** a header with a secret-like name holds a plain value
- **THEN** the parse fails with `ErrPlainSecret` and the error names the route that stores a secret

#### Scenario: A list of secret items
- **WHEN** an administrator calls `GET /api/agent/secrets`
- **THEN** each entry has a reference, a name and a time, and no value

### Requirement: A used secret item cannot be deleted
The server SHALL answer 409 to `DELETE /api/agent/secrets/{ref}` while a stored document refers to the item.

#### Scenario: Delete while referenced
- **WHEN** the current or a pending document refers to the item
- **THEN** the answer is 409 and the item stays

### Requirement: The base URL is checked where it is used
The function `egress.CheckModelURL(rawURL, a, publicOnly)` SHALL check the scheme and the host of a model URL against the always-denied list and the allowlist, with no I/O. The function `egress.CheckModelAddrs(rawURL, addrs, allow, publicOnly)` SHALL check the addresses that the caller resolved. The caller resolves the host and checks again at connect time. A rule of the allowlist SHALL NOT allow an always-denied range.

#### Scenario: A metadata address
- **WHEN** a URL has a link-local address, or the addresses that the caller resolved for it hold a link-local address
- **THEN** the function (`CheckModelURL` or `CheckModelAddrs`) returns the refusal error and the check of the allowlist does not change it

#### Scenario: No production caller yet
- **WHEN** this change is in the server
- **THEN** this change adds no production caller of the functions and the functions write no audit entry; the first caller and its audit entry are in the change `agent-connection-probe`

### Requirement: A disconnect removes everything in one transaction
`DELETE /api/agent/connection` SHALL remove the current document, each pending document and the reference rows in one transaction.

#### Scenario: Disconnect with a pending document
- **WHEN** a pending document exists and an administrator disconnects
- **THEN** no document and no reference row remains

#### Scenario: Disconnect with no document
- **WHEN** no document exists and an administrator disconnects
- **THEN** the answer is 404 with the code `agent-connection.not-connected`, and the server writes a denied audit entry

### Requirement: Each route checks its action
Each route under the NEW path prefix `/api/agent/` SHALL check the action `server:manage-agent` on `@server`. The allowlist routes SHALL check `server:manage-settings`. A denial SHALL write an audit entry.

#### Scenario: A principal without the grant
- **WHEN** a principal without the grant calls any of the routes
- **THEN** the answer is 403 and the audit log has an entry
