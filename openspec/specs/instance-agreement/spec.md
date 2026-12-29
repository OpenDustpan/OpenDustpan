# instance-agreement Specification

## Purpose
Define the record that each start of a server process compares itself with, so that the processes of one installation agree on the audit signing keys and the bootstrap admin tokens.

## Requirements

### Requirement: Each start knows every recorded audit signing key

The installation SHALL keep a record of each public key that signs its audit checkpoints. A start with signed checkpoints on SHALL compare its signing key and its verify keys with the record, in one transaction under a lock, before it answers a request and before it signs a checkpoint. It SHALL refuse to start when it does not know a recorded key. The error SHALL name the instance that recorded the key, SHALL tell the operator to compare the key ID with the start log of that instance before the operator trusts the key, SHALL show at most 4 keys with the count of the others, and SHALL end with the keys. Else it SHALL record its own key when the record does not hold it. A start with signed checkpoints off SHALL compare no key.

#### Scenario: First start with no record
- **WHEN** a server with a signing key starts and the record is empty: on a new database, at the first start with signed checkpoints on, or after a person deleted the rows
- **THEN** the server starts, and the record holds its public key

#### Scenario: Change of the key on two instances
- **WHEN** the operator adds the new public key to the verify keys of each instance, then changes the signing key of one instance after the other, with the old public key as a verify key
- **THEN** each start passes, each instance checks the checkpoints of both keys, and no scope counts as invalid at any step

#### Scenario: New key without the recorded key
- **WHEN** a server starts with a new signing key and its verify keys do not hold a recorded key, also when it is the only server
- **THEN** the start fails, the error names `--audit-verify-keys-file` and shows the recorded public key as a line of that file, and no scope counts as invalid

#### Scenario: Repair by copy and paste
- **WHEN** the operator copies the line of the error into the verify keys file and starts the server again
- **THEN** the server starts

#### Scenario: Restart of an instance with the earlier key
- **WHEN** an instance that still signs with the earlier key restarts during the change and knows the new key
- **THEN** it starts, and the record does not change

#### Scenario: Two first starts at the same time
- **WHEN** two servers with different keys that do not know each other start at the same time on an empty record
- **THEN** exactly one of them starts

### Requirement: A refused start leaves the record unchanged

A start SHALL compare its signing key, its tokens and the salt of the tokens before it writes a part of the record. It SHALL compare and write them in one transaction. This comparison SHALL be the last step of the start, after each other step that can refuse. A start SHALL also compare them before its first write, and this first comparison SHALL write nothing. A start that the first comparison refuses SHALL write only its denied entry.

#### Scenario: New key with a moved token
- **WHEN** a server starts with a new signing key and with a token that is recorded for another position
- **THEN** the start fails, the record does not hold the new key, and an instance with the earlier key and tokens restarts

#### Scenario: Refusal of another step
- **WHEN** another step of the start refuses, for example because nobody could sign in
- **THEN** the record does not change

#### Scenario: Wrong tokens with a wrong issuer
- **WHEN** a server starts with a token that is recorded for another position and with a wrong issuer of a sign-in provider
- **THEN** the start fails, the issuer is not stored, and an instance with the correct issuer and tokens starts

#### Scenario: Wrong tokens with the audit chain off
- **WHEN** the audit chain is on and a server starts with a token that is recorded for another position and with `--audit-chain=off`
- **THEN** the start fails, no chain change waits, and the installation is not in maintenance mode

#### Scenario: Certificate that does not load
- **WHEN** a server runs with a new signing key and a TLS file that it cannot load
- **THEN** it stops before the start steps, and the record does not hold the new key

### Requirement: One bootstrap admin token has one subject

The installation SHALL keep, for each position of the list of bootstrap admin tokens, a verifier of each token that the position had. A start SHALL compare its list with the record, in one transaction under a lock, before it answers a request. It SHALL refuse to start when a token is recorded for another position. It SHALL record a token that the record does not hold for the position of the token.

#### Scenario: First start with no record of tokens
- **WHEN** a server starts and the record is empty
- **THEN** the server starts, and the record holds one row for each token

#### Scenario: Another order
- **WHEN** a server starts with two recorded tokens in the other order
- **THEN** the start fails, and the error names the setting, the positions and the ID of the row, and holds no token and no verifier

#### Scenario: Replaced token
- **WHEN** one instance starts with a new token at position 2 while another instance still has the old one
- **THEN** both tokens sign in as `admin-2`, and a lock of the old token opens with the new one

#### Scenario: Instance with an earlier token
- **WHEN** a server starts with a recorded token that is not the newest one of its position
- **THEN** the server starts, and its log has a warning with the position and the ID of the row, and with no token and no verifier

#### Scenario: Too many tokens
- **WHEN** the list holds more than 32 tokens
- **THEN** the start fails, and the error names the limit

#### Scenario: A position with many tokens
- **WHEN** a position that has 8 recorded tokens gets a new one
- **THEN** the start drops the oldest row, and the audit entry names it

### Requirement: The stored verifier does not help to guess a token

The verifier SHALL be a memory-hard hash with a random salt of the installation. No log line, no error, no audit entry, no API answer and no backup of OpenDustpan SHALL hold a token or a verifier. A dump of the database and a copy of the SQLite file hold the verifiers and the salt, and the documentation SHALL say so.

#### Scenario: Read of the record
- **WHEN** an administrator reads the recorded tokens
- **THEN** the answer holds the ID, the subject, the time and the instance, and no verifier

### Requirement: A start refuses a record that it cannot compare

A start SHALL refuse when recorded tokens exist and their salt does not, and when the stored salt or cost is not the one of a recorded token. It SHALL refuse when a row of the record is damaged. A verifier whose last part is not the base64 text of 32 bytes with no padding is damaged. The error SHALL name the table and, when the ID of the row passes its format check, the ID. The documentation SHALL hold the statements of the repair for each database, with the salt before the tokens.

#### Scenario: Lost salt
- **WHEN** a person deletes the row of the salt and a server starts, in the recorded order or in another one
- **THEN** the start fails, the error names both tables and the repair, and the record does not change

#### Scenario: Other salt or cost
- **WHEN** the stored salt or cost is not the one of a recorded token
- **THEN** the start fails, and the error names the ID of the row and the repair

#### Scenario: Repair in the database
- **WHEN** the operator runs the statements of the guide for the named row or for the whole record
- **THEN** the next start passes

#### Scenario: Start between the statements of a repair
- **WHEN** a server starts after the statement that deletes the salt and before the statement that deletes the tokens
- **THEN** the start fails and records no token

### Requirement: The record is visible and an administrator can correct it

The server SHALL answer the recorded keys and the recorded tokens through the API, and SHALL let an administrator delete one row. Each added, dropped or deleted row SHALL have an audit entry in the same transaction. A refused start SHALL write an audit entry with the outcome `denied`, or a warning in its log when the server has no audit store. Each `DELETE` SHALL need a recent sign-in while the setting `freshAuthEnabled` is on. A server SHALL refuse to delete the key that it signs with. Each `DELETE` SHALL take the `Idempotency-Key` header.

#### Scenario: Deliberate new order
- **WHEN** an administrator deletes the rows of the tokens, stops each instance and starts them with the new order
- **THEN** each start passes

#### Scenario: Repeat of a delete
- **WHEN** a caller sends a `DELETE` again with the same `Idempotency-Key` header
- **THEN** the answer is the stored one, and the server deletes nothing and writes no audit entry

#### Scenario: Delete in maintenance mode
- **WHEN** a caller sends a `DELETE` in maintenance mode
- **THEN** the server deletes the row when the request has no `Idempotency-Key` header, and answers 503 and keeps the row when it has one

#### Scenario: Delete with no right
- **WHEN** a caller without the action sends a `DELETE`
- **THEN** the answer is 403, and the row stays

#### Scenario: Delete with an access token while recent sign-in is on
- **WHEN** the setting `freshAuthEnabled` is on and a caller sends a `DELETE` with an access token
- **THEN** the answer is 403 with the code `mfa.fresh-step-required`, and the row stays

#### Scenario: Delete of the key in use
- **WHEN** a caller sends a `DELETE` for the key that the answering server signs with
- **THEN** the answer is 409 with the code `agreement.key-in-use`, it names `--audit-checkpoints=false` and the two key file settings that must be unset, and the row stays

#### Scenario: Forget a key
- **WHEN** the operator starts each server with checkpoints off and without the two key file settings, deletes the key, and starts each server with another key and checkpoints on
- **THEN** each start passes, and the record holds the other key only

#### Scenario: Refused start in the audit log
- **WHEN** a start is refused
- **THEN** the audit log of the installation holds one entry with the outcome `denied` and the instance ID as the subject

#### Scenario: Restore
- **WHEN** a restore replaces the data of the installation
- **THEN** the record keeps its live rows
