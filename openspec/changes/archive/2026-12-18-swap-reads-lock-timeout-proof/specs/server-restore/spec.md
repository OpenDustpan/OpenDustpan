## ADDED Requirements

### Requirement: A waiting restore swap does not stop new reads

While a restore swap waits for the swap lock behind a long snapshot read, for example a backup, a new snapshot read SHALL wait for the swap lock for at most one lock attempt of the swap, and SHALL NOT wait until the long read ends. The test of this rule SHALL measure the lock wait of each new read on the server with a lock timeout on the session of the read, and SHALL NOT measure time on the client.

#### Scenario: New reads during a waiting swap
- **WHEN** a long snapshot read holds the swap lock, the swap waits for the lock, and five new snapshot reads start
- **THEN** each new read ends before its lock timeout, and the swap ends only after the long read ends

#### Scenario: A swap that queues new reads
- **WHEN** an attempt of the swap waits for the lock with no lock timeout
- **THEN** the lock timeout of the first new read fires and the test fails
