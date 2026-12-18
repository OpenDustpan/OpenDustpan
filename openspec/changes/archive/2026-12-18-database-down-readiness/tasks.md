## 1. Failing tests

- [x] 1.1 Add the store tests for a stale connection after an outage.
- [x] 1.2 Add the tests of the two log fields.

## 2. Implementation

- [x] 2.1 Ping each idle connection in `Store.Ping` and reset the pool after a failed ping.
- [x] 2.2 Add the classes to `durable.ErrorClass` and the field to the allowlist append log.
- [x] 2.3 Send a request to a route that reads the database in the e2e step after the recovery.

## 3. Check

- [x] 3.1 Each new guard fails a test when removed.
- [x] 3.2 `make test-changed` passes.
