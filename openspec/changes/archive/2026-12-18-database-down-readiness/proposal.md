---
version: 1
---

Issues: #3703, #4014.

## Why

**Persona: operator.** After the database restarts, the operator waits for `/health/ready` and then sends requests. Two faults:

1. `/health/ready` answers 200 while the pool still holds a connection of the old session. The next API request answers 503 `namespace.unavailable` (#4014).
2. During the outage, the log line of a failed claim of a durable operation holds `"error":"error"`, and the line of a failed append of an IP allowlist denial has no cause (#3703). The answer for a request outside no list is already 503 on main, not 403: `failedReadChecker` sets the unavailable flag, and a test covers it.

## What Changes

- `Store.Ping` of the PostgreSQL adapter pings each idle connection after its own ping. A connection that does not answer closes, and the ping fails once.
- A failed ping resets the pool, at most once in 5 seconds, and logs the reset with the reason `ping-failed`. A connection in use during the outage closes when it is released.
- `durable.ErrorClass` names `database_unavailable` and `database_unreachable`.
- The log line of a failed append of an allowlist denial has `database_unavailable`.
- The e2e step of the stopped database sends `GET /api/dustpan/v1/settings` at once after `/health/ready` answers 200.

Upgrade path: none.

## ADR check

No ADR decides this. The change keeps ADR 32 decision 3 (the readiness probe pings the store).

## Open questions

none
