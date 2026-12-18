## ADDED Requirements

### Requirement: A store error holds no driver error

An SQL adapter SHALL NOT return the error of its driver to a caller in a way that the caller can match. The error of a failed step SHALL name the step and keep the text of the cause, and its chain SHALL hold only a database that does not answer, `context.Canceled`, `context.DeadlineExceeded` and the sentinels of the port. This holds for the inserts of the quota reservation and its keys, and for each failed query of the sweep store, in the SQLite and the PostgreSQL adapter.

#### Scenario: Insert of a reservation fails
- **WHEN** the database refuses the insert of a quota reservation, or the insert of one of its keys
- **THEN** the error names the step, and `errors.As` finds no `*sqlite3.Error` and no `*pgconn.PgError` in it

#### Scenario: Insert of a sweep target fails
- **WHEN** the database refuses the insert of a sweep target
- **THEN** the error says "insert sweep target", and `errors.As` finds no driver error in it

#### Scenario: Canceled call
- **WHEN** a query fails because the context ended
- **THEN** `errors.Is` finds `context.Canceled` or `context.DeadlineExceeded` in the error
