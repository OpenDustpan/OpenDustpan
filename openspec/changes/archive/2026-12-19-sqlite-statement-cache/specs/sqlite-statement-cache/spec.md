## ADDED Requirements

### Requirement: A SQLite connection reuses its prepared statements

Each connection of the SQLite store SHALL keep up to 256 prepared statements by query text and SHALL reuse a kept statement for the next call with the same text. A kept statement SHALL serve one call at a time. When the call ends, the store SHALL reset the statement and clear its bindings, so that no value of one call reaches the next. When the reset fails, the store SHALL finalize the statement and drop it from the cache.

#### Scenario: Checkpoint save
- **WHEN** a checkpoint save runs its statements on a connection that ran them before
- **THEN** no statement of the save compiles its text again

#### Scenario: A value of the call before
- **WHEN** a call binds a secret to a kept statement and a later call runs the same statement with no binding
- **THEN** the later call reads NULL, not the secret

#### Scenario: Same text in use
- **WHEN** a caller prepares a text whose kept statement is in use
- **THEN** the caller gets a statement of its own, and both calls read their own values
