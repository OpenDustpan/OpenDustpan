## ADDED Requirements

### Requirement: A person rotates the signing key of a webhook destination

The server SHALL let a caller with `namespace:manage-notifications` add a second signing key to a webhook destination and delete one of two keys. The server SHALL make the key, answer its value once, in the answer of the add, and write one audit entry that names the key by its ID for each change. A read SHALL list the IDs of the keys and no value.

#### Scenario: Add and delete
- **WHEN** a person adds a second key and then deletes the first
- **THEN** each request between the two changes has one signature of each key, and each later request has one signature of the new key

#### Scenario: A third key
- **WHEN** a person adds a key to a destination that has two
- **THEN** the answer is `409 sink.signing-key-limit` and nothing changes

#### Scenario: The only key
- **WHEN** a person deletes the only key of a destination
- **THEN** the answer is `409 sink.signing-key-last` and nothing changes

#### Scenario: Not a key of the destination
- **WHEN** a person deletes the ID of the URL item, or of a key of another destination
- **THEN** the answer is `404 sink.signing-key-not-found` and nothing changes

#### Scenario: A replay
- **WHEN** a request repeats an add with the same `Idempotency-Key`
- **THEN** the answer is 409 with the ID of the key and without its value, and no other key is made

### Requirement: A rotation keeps each approved subscription

A change of only the signing keys of a webhook destination SHALL suspend no subscription and SHALL skip no pending delivery. A new URL or a new host, and a new access token of a chat destination, SHALL suspend and skip as before.

#### Scenario: Deliveries wait during a rotation
- **WHEN** a destination has pending deliveries and a person adds or deletes a signing key
- **THEN** the subscriptions stay active and the deliveries stay pending

#### Scenario: A rotation during a send
- **WHEN** the keys change between the two reads of a send
- **THEN** the delivery stays pending for its next attempt

#### Scenario: A key and the URL change together
- **WHEN** one write changes the URL and a signing key
- **THEN** the subscriptions suspend and the pending deliveries skip

#### Scenario: A deleted key
- **WHEN** a delivery waits for its next attempt and a person deletes a key
- **THEN** the next attempt has no signature of that key

### Requirement: The administrators learn of each change of a signing key

Each write that adds or deletes a signing key of a webhook destination SHALL append one `sink.signing-key-changed` for the administrators of the scope in the same transaction. The notification SHALL name the key by its ID and SHALL hold no value. The server SHALL send it only through a subscription whose creator can manage the notifications of the scope.

#### Scenario: Add and delete
- **WHEN** a person adds a key and deletes another
- **THEN** the outbox holds one notification for each change, with the ID of the key and the person who made it
