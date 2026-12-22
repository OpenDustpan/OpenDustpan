## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 TestDropOldLiveSchemaRetriesOnHeldLock in pkg/backup/restore_drop_test.go failed on main. Check that the worker defers past the failure limit and finishes after unlock with one swap. TestDropCleanSchemasRollsBackOnPreviousSchemaLock in internal/store/postgres checks rollback, retry and an idempotent rerun on PostgreSQL.
- [x] 1.2 Readiness tests for the lag of the shared cursor and for the chain gate, as two tests: `TestReadinessReflectsSinkLag` in pkg/dustpan/health_sink_test.go and `TestReadinessReflectsSharedChainGate` in pkg/dustpan. Check: `go test ./pkg/dustpan/ -run TestReadinessReflects -count=1`

## 2. Implement

- [x] 2.1 The fenced cleanup step drops the old schema, whose name it derives from the restore ID, with a lock_timeout. It counts at most 10 waits (`cleanup_deferrals`, `cleanup_wait`), shows them in `cleanup` of the restore, and writes an audit entry at the first wait and at the tenth. The tenth wait ends the restore with `ErrCleanupDeferralLimit`, and the restored data stays live. The state `dropping` and the field `staging_schema` are gone from this change: see the revision in proposal.md. Check: `go test ./pkg/backup/ -run TestDropOldLive -count=1`
- [x] 2.2 The lag of the shared sink cursor and the chain gate feed readiness, with a limit of 300 s and a recovery of 30 s. Check: `go test ./pkg/dustpan/ -run TestReadinessReflectsSinkLag -count=1`
- [x] 2.3 The server does not retry a state upload. Check: `go test ./pkg/workspace/ -run TestFinalizeRetryOnly -count=1`

## 3. Side effects (computed from main)

- [x] 3.1 The round trips of the sink probe have a budget in `internal/servertest/roundtrips_sink_test.go`. No other request flow changes. Check: `TestRoundTripsOfSinkProbe`.
- [x] 3.2 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [x] 4.1 The guides have the pages: docs/guides/backup-restore-upgrade.md for the waits of the cleanup, and docs/guides/several-instances.md and docs/guides/observe.md for `sink-lag` and `chain-gate`. The NEW file e2e/restore_drop_readiness_test.go drives both paths: `TestRestoreDropWaits` and `TestReadinessNamesSinkLag`. Check: `E2E_SERVER=binary go test -tags e2e -run '^(TestRestoreDropWaits|TestReadinessNamesSinkLag)$' ./e2e/`
- [x] 4.2 Hostile input: `TestDropCleanSchemasRefusesWrongSchema`. PostgreSQL restore path: `go test -timeout 60m ./internal/store/postgres/ -run Restore -count=1`. CI runs the full check.

## 5. OpenTofu retry checks for task 2.3

- [x] 5.1 Check that an unavailable store before finalize returns the error after one attempt. A client retry with the same upload capability and content succeeds. A replay does not finalize again. Check: `TestFinalizeRetryOnly`.
- [x] 5.2 Check the restore race between two services on the same SQLite database. Both pass the local retry check. Only one restore becomes current. The other discards its pending row and blob. Check: `TestRestoreAcrossInstancesWritesOnce`.
- [x] 5.3 No store result proves that the finalize transaction rolled back when the database is unavailable, so there is no backoff in the server (ADR 298 decision 2). The blob stays on an unknown commit outcome.

## 6. API readiness with shared audit cursors

- [x] 6.1 TestReadinessReflectsSinkLag exercises the API probe on SQLite with a second lease holder advancing the shared cursor. Cover the 300 second boundary, recovery after 30 seconds, clock failure and a disconnected caller. TestReadinessReflectsSharedChainGate covers the chain independently.
- [x] 6.2 Read configured sink lag through the shipper on database time. Keep workers running during lag. Bound the stored chain state in the failure log.
- [x] 6.3 With sinks configured, expose the fixed 300 second readiness limit as the read-only installation setting audit-sink-max-lag-seconds and as auditSinkMaxLagSeconds in capabilities for caller:read. TestReadinessReflectsSinkLag checks both while readiness answers 503.
- [x] 6.4 Measure and bound the PostgreSQL reads of the API sink probe. With three sinks and 2 or 1,000 scopes, the probe used 16 or 6,004 round trips on PostgreSQL 18.6 over TCP. `TestRoundTripsOfSinkProbe` checks four at both sizes after batching. One reads database time and each sink uses one statement. The count excludes prepares. The database still checks each scope.
- [x] 6.5 Verify the multi-instance path with a real worker. `TestReadinessAfterPostgresWorker` runs two servers against one PostgreSQL schema. The API reports sink lag, the worker ships entries to a file, and the API sees the committed cursor and recovers after 30 seconds.
