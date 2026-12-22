# instance-agreement Specification

## Purpose
Define the record that each start of a server process compares itself with, so that the processes of one installation agree on the audit signing keys and the bootstrap admin tokens.

## Requirements

### Requirement: Each start knows every recorded audit signing key

The installation SHALL keep a record of each public key that signs its audit checkpoints. A start with signed checkpoints on SHALL compare its signing key and its verify keys with the record, in one transaction under a lock, before it answers a request and before it signs a checkpoint. It SHALL refuse to start when it does not know a recorded key. Else it SHALL record its own key when the record does not hold it. A start with signed checkpoints off SHALL compare nothing.

#### Scenario: First start with no record
- **WHEN** a server with a signing key starts and the record is empty, also when checkpoints of that key exist from before an upgrade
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

#### Scenario: Too many tokens
- **WHEN** the list holds more than 32 tokens
- **THEN** the start fails, and the error names the limit

#### Scenario: A position with many tokens
- **WHEN** a position that has 8 recorded tokens gets a new one
- **THEN** the start drops the oldest row, and the audit entry names it

### Requirement: The stored verifier does not help to guess a token

The verifier SHALL be a memory-hard hash with a random salt of the installation. No log line, no error, no audit entry, no API answer and no backup SHALL hold a token or a verifier.

#### Scenario: Read of the record
- **WHEN** an administrator reads the recorded tokens
- **THEN** the answer holds the ID, the subject, the time and the instance, and no verifier

### Requirement: The record is visible and an administrator can correct it

The server SHALL answer the recorded keys and the recorded tokens through the API, and SHALL let an administrator delete one row. Each added, dropped or deleted row SHALL have an audit entry in the same transaction. A refused start SHALL write an audit entry with the outcome `denied`.

#### Scenario: Deliberate new order
- **WHEN** an administrator deletes the rows of the tokens, stops each instance and starts them with the new order
- **THEN** each start passes

#### Scenario: Delete with no right
- **WHEN** a caller without the action sends a `DELETE`
- **THEN** the answer is 403, and the row stays

#### Scenario: Refused start in the audit log
- **WHEN** a start is refused
- **THEN** the audit log of the installation holds one entry with the outcome `denied` and the instance ID as the subject

#### Scenario: Restore
- **WHEN** a restore replaces the data of the installation
- **THEN** the record keeps its live rows
