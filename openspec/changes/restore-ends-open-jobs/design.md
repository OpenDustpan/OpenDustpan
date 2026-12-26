## Where the jobs end

The end of the jobs runs in the transaction of the swap, after the copy of the durable operations and of the audit chain. So no reader sees restored data with an open apply, and no crash leaves one. The jobs end through the same store code as each other end of a job.

A step after the swap cannot give this. A reconcile can dispatch between the swap and that step.

## Which jobs end

`Job.EndsAtRestore` reads the operation, the executor and the state. The state column selects the rows. A job that ended stays as it is, also when its body does not decode. The check of the stage refuses a backup with an open job that does not decode. The swap ends such a job too, as a second layer.

## The lock

The restore sets the lock with the holder `housekeeping:restore`. The lock has a new ID. Its reason and the audit entry name the job, and no field of the lock holds it: so a rule that lets a job end a lock that names the job never matches the old job. These layers do not rely on each other:

1. No principal and no token can have a subject with the prefix `housekeeping:`.
2. The workspace service refuses the holder by its name for a lock, an unlock, a declare, a streamed write and a restore of a version. It also refuses each job that sends a force-unlock.
3. Each adapter (the TFE-compatible API and the HTTP backend) refuses the holder by its name.
4. The ID of the lock is new, so the ID of the lock from before the restore names no lock.

A column for the mark was considered. It would add a value to the schema of both dialects, to both backup formats and to each test value of a lock. It would say the same as the holder, so it would be no new layer.

## One function for each move of a job

A change of a job and the end of a job by a restore share `moveEffects`. It ends the open proxy logs of the phase with their audit entry, settles the operations, sets the time of the new state and starts the follow-up. So a new step there applies to a restore too. The late close, the end of a claimed operation and the check of a claim stay with the change of a job: a restore has no event and no claim.

## The cleanup of a write-back

`EndRestored` ends a job with no event, so it starts the cleanup itself (`job.KindAbandon`), after it cancels the operations of the phases. The start key holds the time of the end, so an operation of an earlier end does not stand in for it. The cleanup waits while the installation is in maintenance mode.

The cleanup reads the Git host before each change. It changes nothing when a person merged the review request, and it keeps a branch with a commit of a person. Without this change, the reconcile ended the same job after a restore and started the same cleanup.

## The late runner

The control tables stay live through a restore, so the session of a runner exists after it. The restore can take longer than the lease of the claim. The session lookup then says that the claim is lost.

`runner.SessionReader.EndedSession` returns the facts of such a session in their own type, `runner.EndedSession`. It is no `runner.Session`, so no code can read or write under it. The server checks the proof with the key of that session, and then records the result.

The entry has no text of the runner. A second send of the same report writes no second entry. A step that the job does not have, and a report of a job that does not exist, go through the limiter of the denials, because their number has no bound. The store keeps no mark for them. The rate limit of the session applies to each late report.

## Contract

`GET /api/dustpan/v1/restores/{id}` gets one optional field. It is absent when the restore ended no job and no workspace stays locked. The authorization, the status codes and the error codes do not change.

```json
"jobs": {"canceled": 1, "failed": 2, "lockedWorkspaces": 1}
```

A job document gets one optional field. `at` is a time in RFC 3339 and UTC.

```json
"restored": {"restoreID": "rst-…", "at": "2026-12-23T01:02:03Z", "stateInBackup": "running"}
```

`restoreID` is absent for a swap that no restore operation started.

```go
// EndedSession returns ErrNotFound for an unknown session and for a session
// whose claim is live, and ErrRetired for a retired runner.
EndedSession(ctx context.Context, id string) (EndedSession, error)
```

No table and no column changes.
