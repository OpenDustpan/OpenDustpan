## ADDED Requirements

### Requirement: plain-versus-claim-order

When a plain lock request races a held whole-unit lock, the server SHALL grant the lock to one holder and refuse the other request.

#### Scenario: Plain races held whole-unit lock
- **WHEN** plain run requests the lock while a runner job holds the whole-unit lock
- **THEN** server refuses the second locker with no lost update, and the client can wait with lock-timeout
