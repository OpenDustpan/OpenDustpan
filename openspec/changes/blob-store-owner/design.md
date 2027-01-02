# Design: the owner of the blob store

## Authority before the marker check

ADR 490 keeps ADR 281 decisions 1, 2 and 11. Only the storage or credential layer can grant authority over the target. Bind the writable installation to its target outside the copied data. Give a clone separate write credentials and storage. Deny production deletes, replacement, retention changes and lifecycle changes to the clone. Isolate directories by mount and OS identity. Use read-only recovery without this boundary. A clone with identical credentials requires external fencing.

The tables below detect collisions. The state `owned` means only that the marker check passed. Every destructive operation, including batch deletion, marker cleanup, rollback, expiry and purge, also needs current external authority. Preserve the existing attempt deadline, grace, live row and backup guards at each retry. A separate backup target has its own boundary.

## Contract

### Control tables

SQLite uses INTEGER for counters and Unix milliseconds. PostgreSQL uses bigint.
Both use text for all other fields. All fields are required unless marked nullable.
Each primary key and unique constraint supplies its own index.

| Table | Columns and indexes |
| --- | --- |
| `blob_store_owner` | `id` integer primary key constrained to 1, `current_token` text referencing `blob_store_tokens.token`, `marker_put_at_ms` nullable, `changed_at_ms`, `state` text constrained to owned or stopped, `reason` nullable text, `stopped_at_ms` nullable, `epoch` counter |
| `blob_store_tokens` | `token` text primary key, `sequence` unique counter, `created_at_ms` indexed for expiry |
| `blob_store_foreign_markers` | `name` text primary key, `first_seen_at_ms`, `removed_at_ms` nullable, index on `(removed_at_ms, name)` |

### Owner API

Both routes use installation scope. Neither uses an ETag or paging. The digest covers the complete current set of foreign markers. A failed or truncated listing cannot supply a digest or permit takeover. Times ending in Ms are Unix milliseconds. Durations ending in Seconds are whole seconds.

- `GET /api/dustpan/v1/blob-store/owner` needs `installation:store-check`. No body. A 200 response has this shape. The digest is opaque and can be null when a listing fails. Only current foreign markers appear in the array, up to 100. Removed markers remain in the audit history.
  ```json
  {"state":"stopped","reason":"unknown-marker","stoppedAtMs":1700000000000,"markers":[{"name":"store-owner/example","firstSeenAtMs":1700000000000}],"digest":"opaque","pendingCount":2,"pendingBytes":512,"oldestAgeSeconds":20,"tokenPeriodSeconds":600,"waitSeconds":1800,"checkPeriodSeconds":60,"checkReuseSeconds":30}
  ```
  For owned state, reason and stoppedAtMs are null. A database read failure returns 500 `server.internal`.
- `POST /api/dustpan/v1/blob-store/owner/take` needs `installation:take-blob-store` and the sensitive action check. Request `{"reason":"old deployment fenced","digest":"opaque"}`. The server verifies fencing independently of the caller. A 200 answer `{"earliestDeleteAtMs":1700001800000}` gives a lower bound. All deletion checks still apply. Return 400 `request.invalid-object` for invalid input, 403 `mfa.fresh-step-required` for missing freshness, 409 `blob-store.already-owned` for an owned target, 409 `blob-store.owner-changed` for stale evidence or an unverified binding, and 500 `server.internal` for storage failure.
- Both routes return 401 `auth.unauthenticated` or 403 `access.denied` before disclosing state. See `identity.ErrUnauthenticated` and `identity.ErrDenied` in pkg/identity/identity.go:28,34. Task 3.2 tests both conflict codes separately.

## Data

**In the database**, three control tables. A backup leaves them out, and a restore keeps the live rows.

`blob_store_owner`, one row:

| Column | Meaning |
| --- | --- |
| `current_token` | the token whose marker must be in the store |
| `marker_put_at_ms` | the time when a process confirmed the put of this marker, or null |
| `changed_at_ms` | the time when this token became the current one |
| `state` | `owned` or `stopped` |
| `reason`, `stopped_at_ms` | why and when the deletes stopped |
| `epoch` | a counter. Each stop, each takeover and each lost marker raises it |

`blob_store_tokens`: each token that this database made, with a sequence number and its time. A row stays for 30 days, and the row of the current token always stays.

`blob_store_foreign_markers`: each unknown marker that a check saw, with the time of the first sight and the time when a takeover removed it, or null.

**In the blob store**: an empty object `store-owner/<token>`, the marker. The token has 32 random lowercase letters and digits. It is not a secret and names no installation. An API answer and a log show its first 8 characters only. The prefix `store-owner/` is reserved: an audit sink and an import cannot use it.

All times come from the clock of the database.

## Fixed values

| Value | Setting shown | Number |
| --- | --- | --- |
| Token period | `blobs.ownerTokenPeriod` | 10 minutes |
| Wait before the first delete | `blobs.ownerWait` | 30 minutes |
| Time between two checks of a process | `blobs.ownerCheckPeriod` | 1 minute |
| Longest gap between two checks in the wait | none | 5 minutes |
| Reuse of a positive check by a delete | `blobs.ownerCheckReuse` | 30 seconds |
| Largest number of markers read | none | 100 |

The values are read-only, because a smaller wait would break the rule.

## One way to change the token

A new installation, the period, a stop, a lost marker and a takeover all use the same steps:

1. In one transaction: add a token to `blob_store_tokens`, make it the current one, set `marker_put_at_ms` to null. The transaction compares the old token and the old state, so of two replicas one wins.
2. Put the marker. "The object exists" counts as success.
3. Set `marker_put_at_ms`, only when the token is still the current one.

While `marker_put_at_ms` is null, no process deletes, and each process tries steps 2 and 3 again at each check. The wait goes on. The older marker of this database stays until step 3 is done, so the store always has a marker of this server. So a crash or a failed put needs no special case.

The token is in the database before its marker is in the store. So a database knows each marker that it made, also when a put of a suspended process arrives late.

## The check

Each process of each component checks each minute. The check does not use the job runner, so a long job or the maintenance mode does not stop it. It lists `store-owner/` first and reads the tables after that.

| Marker in the store | Meaning | Action |
| --- | --- | --- |
| the current token | good | none |
| an older token of this database | garbage | delete it, only when `marker_put_at_ms` is set |
| a foreign marker that a takeover of this database removed | garbage | delete it |
| any other object under `store-owner/` | unknown | stop |
| more than 100 objects | too many | stop, `too-many-markers` |
| the current token is missing, with `marker_put_at_ms` set and the state `owned`, in each check for 2 minutes | lost | a new token, and `epoch` + 1 |

- "Older" means a smaller sequence number than the current token of a read that came after the listing. So a check never deletes the marker of a new token.
- An object with a name that is not a token is unknown too. A later version can use another form, and an older server must not ignore it. The message gives the prefix and says how to look at it.
- An error of the database or of the store refuses the delete and changes nothing.
- When the period is over and the state is `owned`, the process changes the token.

Only the marker result can be cached for up to 30 seconds. A known conflict invalidates it immediately. Never cache permission to delete.

## The wait of a process

The marker gate opens only when all of these are true. It keeps them in its memory, because a copy of the database does not have this memory.

- After its start, it saw a change of the token, and then saw the new marker in a listing.
- 30 minutes passed after that, on the clock of the database and on the monotonic clock of the process.
- No check in this time found an unknown marker, no two checks were more than 5 minutes apart, and `epoch` did not change.
- The state is `owned`.

When one of them becomes false, the wait starts again. A null `marker_put_at_ms` also refuses a delete, but it does not start the wait again.

## A stop

In one transaction that needs the state `owned`: `state` = `stopped`, the reason, the time, `epoch` + 1, the foreign markers, a new token (step 1 above) and one audit entry of the system. Steps 2 and 3 put the marker of this new token. The other server then finds an unknown marker and stops too. A stopped server changes its token no more, so the two do not answer each other for ever.

A marker may detect a second live deployment. When the original is offline or the listing is late, detection can fail. The independent storage boundary still prevents a production delete. Report refused work by count, estimated bytes and oldest age. Warn before a capacity or retention deadline.

## The stop is loud on both sides

- The installation status and `GET /api/dustpan/v1/blob-store/owner` give the state, the reason, the time, and each foreign marker with the time of its first sight.
- Each process writes a warning at the stop and then each hour, with the command that shows the state.
- A metric gives the state, a second one counts the refused deletes, a third one gives the time of the last token change, and a fourth one counts the lost markers.
- A redaction or a purge that waits names the reason `blob-store-not-owned`.

## The takeover

`POST /api/dustpan/v1/blob-store/owner/take` with `reason` and a digest. The state answer lists the store at that moment, and the digest covers only the foreign markers that are in the store then. Removed markers remain in the audit history and are outside the digest. It needs the new action `installation:take-blob-store` on the installation. The action is on the list of the sensitive actions, so the server asks for a fresh second factor where the installation asks for one.

0. Require `installation:take-blob-store`, a reason and proof that the previous deployment lost write authority. Verify the target and show pending work. Audit the actor, target and fencing evidence. Recheck the binding and digest at commit. A change returns 409.
1. List the markers. When the foreign ones differ from the digest, answer 409 `blob-store.owner-changed`.
2. In one transaction: a new token, `epoch` + 1, and the audit entry with the person, the time, the reason and the markers. The state stays `stopped`.
3. Put the marker and confirm it.
4. Record the foreign markers of the digest as removed, then delete them and the older markers of this database. A later check that still sees one of them does not stop the server.
5. List again. When no unknown marker is there, set `state` = `owned`. When one is there, answer 409 `blob-store.owner-changed`. The token has changed by then, and the state stays `stopped`.

A crash leaves the state `stopped`, and the person runs the command again. Then the wait starts. When the other server still runs with the state `owned`, it stops this server again. So the command says: stop the other server first, or give it its own blob store. A stopped test server that gets its own store needs a takeover there too.

## Where the check sits

`dustpan.NewServer` wraps the blob store one time, before it builds a service. `Delete` runs the check first. Reads pass through. Writes require the separate target permission. A read-only recovery permits no write. The blob cache goes over the checked store. The settings keep the raw store in a struct with a private field that does not implement `blob.Store`, so a service that takes it does not compile. A server whose database adapter has no owner tables does not start.

This covers a server of `NewServer`. A Go program that builds a single service from the SDK passes its own store and has no check. The page of the SDK says so.

A refused delete returns `blob.ErrNotOwner`. No caller retries it at once. The port also gives `MayDelete`, for a caller that writes something before it deletes.

| Place | Change |
| --- | --- |
| Checkpoint sweeps, plans, job logs, source snapshots, registry sweep, item keys | ask `MayDelete` before a run changes a row or writes a probe. A refused run changes nothing, except where a row below says something else |
| `sweepSupersededPage` in `pkg/stack/superseded_sweep.go` | today it drops the mark before the delete. It reads whether the blob must stay, deletes the blob, and drops the mark after that. The port gets a read without the drop. So a refused delete keeps the mark, also in the middle of a page |
| Purge of a stack or a workspace | the blob purge record stays pending with the reason |
| Redaction and key delete | the state stays pending with the reason |
| `noteAttempt` in `pkg/workspace/service.go` | `ErrNotOwner` leaves the old blob to the sweep, and the upload succeeds |
| `refuseStream` in `pkg/workspace/write_state.go` | the same, and the pending row goes, so that the limit of pending writes is not used up |
| `dropFence` in `pkg/workspace/fence.go` | the same as `refuseStream` |
| `sweepExpired` in `pkg/workspace/service.go` | the expired pending rows go as today. Only the deletes of the blobs wait |
| `stageTemp` in `pkg/backup/restore_steps.go` | a new temporary key for each try, and no delete before the put |
| `stepCleanup` in `pkg/backup/restore_steps.go` | `ErrNotOwner` leaves the temporary keys, and the old tables go as today |
| Rollback of registry files in `pkg/backup/restore_registry_files.go` | the file stays as garbage, and the log names it |
| A writer that removes the blob of its own failed write, uploads of an import, staged reports | the blob stays as garbage |

Not covered by the check:

| Place | Why |
| --- | --- |
| Store check | it deletes only objects with a random ID that this check made, and it gets a store for its directory only |
| Start probe of the S3 adapter | it deletes only its own random object, before the server exists |
| Older markers of this database, and the foreign markers of a takeover | they are part of the rule |
| Backup target | it is another store. Its check needs its own change |

## Cases of the operator

| Case | Result |
| --- | --- |
| New installation, or an installation with blobs and no marker | makes its marker, deletes after the wait |
| All servers stopped for a day, then started | the database knows the marker. Deletes start after the wait, with no administrator |
| Restore into the same installation | the live rows stay, so nothing changes |
| Point-in-time restore of the database, or a new database, on the old store | `stopped`. The operator takes over. The page says first what the server will then delete |
| Failover to a replica of the database that missed the last token | `stopped`. The operator takes over |
| A copy of the whole bucket for a copy of the database | the usual order is the database first and the bucket after it, so the bucket has a newer marker and the copy is `stopped`. The operator leaves `store-owner/` out of the copy, or takes over on the copy |
| `opendustpan dev reset` | the database and the blob directory move away together, so the next start is a new installation |

## Security layers

| Layer | Attack or fault | Test |
| --- | --- | --- |
| The check in `Delete` | a caller that forgets the rule | `TestOwnedDeleteRefuses` |
| The type of the raw store | a new service with the raw store | the build |
| The wait in the process | a fresh copy whose token is still current | `TestFreshCopyWaits` |
| The change of the token | an old copy | `TestOldCopyStops` |
| The marker of the stopped server, with retries | a crash of the original after its stop | `TestBothStop`, `TestStopCrash` |
| Two clocks, the gap and the epoch | a clock step, a suspended machine, a missed stop | `TestWaitRestarts` |
| Each other object is unknown | a hostile object, a later version | `TestHostileMarkerNames` |
| The action, the second factor and the digest | a takeover with no right, or on an old view | `TestTakeRefusals` |
| Fail closed | an error of the database or the store | `TestCheckErrorsRefuse` |

## Limits of marker detection alone

These cases describe a marker-only design. The deployment boundary remains mandatory.

- **The original is off** for about 30 minutes or more while the copy runs. The copy becomes the owner.
- **The original cannot reach the store** for about 28 minutes while the copy can.
- **A clone of a running machine**, or a process whose connection moves to a clone of its database, has the memory of the wait. It can delete until the original changes its token, at most about 11 minutes.
- **The store lists a new object 10 minutes late or later.** In the model of the review, the copy deleted in 300 of 300 runs at 12 minutes and in none at 9 minutes. A bucket that is a replica in another region could do this. No listing time grants authority.
- **The store lists each new object more than 2 minutes late.** Each token then counts as lost, and the server never deletes. This is safe. The state stays `owned` and the last change looks new, so the metric of the lost markers shows it.
- **The clone runs an older version** that has no check.
- A person who can write one object under `store-owner/` can stop the deletes, also again after each takeover. This person cannot make a copy delete.
- While both servers are stopped, garbage grows and the write quota counts it.

The guide says first: give each copy its own blob store. A nightly test server on the store of production stops the deletes of production each night.

## Cost

Each process does one listing and one read each minute. A delete adds one of each for each 30 seconds. Task 5.1 measures a checkpoint save with a sweep on the S3 bench, with and without the check.
