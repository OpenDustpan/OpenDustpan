# Delete from the blob store only while the server owns it

## Why

**Persona: operator.** The operator copies the production database to a test server and keeps the blob store setting. The test server then deletes state of production. Nothing warns the operator (issue #6428).

Evidence on `main` at 72b97f2bd, with two SQLite databases over one directory of blobs. To reproduce it in a clean checkout, copy `testdata/copied_database_test.go.txt` from this proposal to `pkg/stack/copied_database_test.go` and run `go test ./pkg/stack -run TestCopiedDatabase`:

```text
--- FAIL: TestCopiedDatabaseKeepsPurgedState
    export: export acme/web/prod: checkpoint content is unavailable
--- FAIL: TestCopiedDatabaseKeepsNewerState
    export: export acme/web/prod: checkpoint content is unavailable
```

## What changes

- The server deletes a live blob only while it owns the blob store. The design gives the rule.
- When it does not own the store, only deletes stop. Each refused delete stays pending with its reason.
- An administrator takes the store over with one action.

## The path of the operator

| Step | Surface | What the operator sees |
| --- | --- | --- |
| 1. Starts a server on a copy, with the blob store of production | log of both servers | `blob deletes stopped: another database uses this blob store`, with the command of step 3 |
| 2. Reads the state | `GET /api/dustpan/v1/blob-store/owner`, `opendustpan store owner` | the state, its reason, the time, the number of unknown markers and what waits |
| 3. Gives the test server its own blob store. Then takes the store over on production | `POST /api/dustpan/v1/blob-store/owner/take`, `opendustpan store take-ownership --reason <text>` | the command prints the danger and asks for a confirmation, or needs `--yes`. The answer has the time of the first delete |
| 4. Reads the effective values | `GET /api/dustpan/v1/settings` | the token period and the wait, read-only |

| Error | Cause | The command that helps |
| --- | --- | --- |
| 409 `blob-store.owner-changed` | A new unknown marker appeared after the operator read the state | `opendustpan store owner` |
| 409 `blob-store.already-owned` | The server owns the store | none needed |
| 403 `access.denied` | The caller lacks `installation:take-blob-store` | ask an administrator of the installation |

## ADR check

- **ADR 281**, "Current rule": ADR 281 with ADR 340. Decision 1 (owner): "Correctness never depends on a store capability". See the open question. Decision 2 (owner): "Conditional writes are not required." The rule uses only objects with different names. Decision 3 (owner): "One delete path". The rule extends it.
- **ADR 280** decision 7 (no delete while a backup runs): the lease of the blob deletes stays. The owner check is one more layer.
- **ADR 74** (no phone-home): the marker goes only to the blob store that the operator configured. It holds a random token.
- **RFC 162** (draft): this change implements option A. An ADR records the answer of the owner.

One possible conflict with an owner-tagged decision: see the open question.

## Open questions

1. **May this protection depend on the listing of the store? (owner)** RFC 162 has the question and the options. A yes changes ADR 281 decision 1 (owner). No code of this change starts before the answer.

Questions that were considered:

- *Can the original win without a person?* Not safely. After a restart, the original and the copy look the same to each other.
- *Does a backup hold the token?* No. A restore keeps the live rows.

## Usability check

A person with a test server on the wrong store reads one log line, runs one command to see the state and one command to end it. The cost: production deletes stop until then.
