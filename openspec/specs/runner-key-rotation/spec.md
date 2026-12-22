# runner-key-rotation Specification

## Purpose
The runner loop replaces the key of its runner before the key expires, and no crash in that time loses the runner.

## Requirements

### Requirement: The runner loop replaces its key
The runner loop SHALL send a rotation with a new key when a heartbeat answer has `rotateKey`. It SHALL store the new key before it sends the rotation. It SHALL send no rotation when the store fails. It SHALL write no private key to the log.

#### Scenario: The server asks for a new key
- **WHEN** a heartbeat answer has `rotateKey`
- **THEN** the loop stores a new key and sends the rotation
- **AND** the later requests use the new key

#### Scenario: The store fails
- **WHEN** the store cannot save the new key
- **THEN** the loop sends no rotation and continues with the old key
- **AND** it tries again after a later heartbeat that has `rotateKey`

#### Scenario: No key store
- **WHEN** the server asks for a new key and the program gave no key store
- **THEN** the loop sends no rotation and writes a warning to the log

### Requirement: An interrupted rotation keeps the runner
The runner loop SHALL keep the old key until a request with the new key succeeds. It SHALL hold at most two keys. It SHALL repeat a rotation with no known result with the same new key. When the server refuses the proof of one key, the loop SHALL send the request again with the other key.

#### Scenario: A lost answer
- **WHEN** the server replaced the key and its answer did not arrive
- **THEN** the loop sends the same rotation again with the old key

#### Scenario: A restart in a rotation
- **WHEN** the runner stops after it stored the new key and starts again with both keys
- **THEN** the loop continues with the key that the server holds

#### Scenario: Neither key works
- **WHEN** the server refuses the proof of both keys
- **THEN** the loop ends with the error of a refused proof
