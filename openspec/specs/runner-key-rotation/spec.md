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
The runner loop SHALL keep the old key until a heartbeat with the new key succeeds and the store has the new key as the current key. No other answer SHALL end a rotation. The loop SHALL hold at most two keys. It SHALL repeat a rotation with no known result with the same new key. While a rotation is open and the server refuses the proof of one key, the loop SHALL send the request again with the other key, at most two times. When a refusal comes after the rotation ended, the loop SHALL send the request again with the current key.

#### Scenario: A lost answer
- **WHEN** the server replaced the key and its answer did not arrive
- **THEN** the loop sends the same rotation again with the old key

#### Scenario: A server that loses the new key
- **WHEN** the server accepts the rotation and then does not have the new key
- **THEN** the loop continues with the old key and sends the rotation again

#### Scenario: A restart in a rotation
- **WHEN** the runner stops after it stored the new key and starts again with both keys
- **THEN** the loop continues with the key that the server holds

#### Scenario: Neither key works
- **WHEN** the server refuses the proof of both keys
- **THEN** the loop ends with the error of a refused proof

### Requirement: The key store cannot harm the runner
The loop SHALL wait for a call of the key store for 10 seconds at most, also when the store ignores its context, and SHALL start no other call before the late one ended. A rotation request SHALL have a deadline of 10 seconds. The log SHALL hold no text of an error of the key store. The loop SHALL refuse a damaged current key. It SHALL drop a damaged next key and write a log record.

#### Scenario: A damaged next key
- **WHEN** the program gives a next key whose public half does not belong to its seed
- **THEN** the loop starts with the current key and makes a new next key at the next rotation
