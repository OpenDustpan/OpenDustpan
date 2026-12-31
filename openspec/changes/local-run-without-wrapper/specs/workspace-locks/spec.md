## ADDED Requirements

### Requirement: plain-versus-claim-queue-order

When a plain lock request races a held whole-unit lock, the server SHALL refuse the plain request immediately and preserve FIFO order for waiting runners.

#### Scenario: Plain races held whole-unit lock
- **WHEN** plain run requests the lock while a runner job holds the whole-unit lock
- **THEN** server returns 409 without a write or a queue entry for the plain caller
