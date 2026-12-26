# Design: the change hold

## The idea

No code decides at the end of a job that a hold is needed. The row exists from the recorded start of
the change, and one path removes it. So an end that nobody thought of leaves the hold in place.

| Event | Transaction | Effect on the row |
| --- | --- | --- |
| The begin record of a step that changes resources | the write of the record (`BeginStep`) | insert, one row for each job and phase |
| A signed success of the phase, in time, with no `leaseLost`, when each changing step that began ended by itself | the end of the phase (`effects`) | delete |
| A signed failure, in time | the same | open question 1 |
| A second changing step of the phase | the write of the record | the row stays, and `opened_at` is never cleared |
| Each other end: `leaseLost`, release, takeover, reconcile, the end of a canceled phase | the same, when the path passes there | set `opened_at` and the reason |
| The lease ends, or the job is damaged, and nothing else runs | none | the row blocks by itself (see below); the periodic step opens it |
| The release by a person | its own | delete, with an audit entry |

A step ended by itself when its end record has an exit code that is not -1 and not 129 to 159.

The request of a cancel does not open the hold. The phase can still end with a signed success.

**The periodic step.** `Store.CancelDamaged` and the end of the claims by the periodic run do not pass
`effects`. `job.reconcile` does not see a job whose lease ended while no runner polls for it: its query
returns only operations that ended or do not exist. So a schedule `change-hold.open` reads the table, and
opens each row whose job is not live. It writes the audit entry and the notification. The hold blocks
before this step too.

## When a row blocks

One function answers, in the transaction of the write:

> A row whose job is not live is **open**, and it blocks each write of the table below. A job is live while
> the lease of the operation in the row is live and `opened_at` is not set.
>
> A row whose job is live blocks each other holder too, with one exception: a new claim, while the job
> holds a live apply claim. Then the overlap rule of the claims decides.

- So two applies with claims that share nothing go on. A normal lock, a write with no lock, a rollback and
  a delete by others are refused during an apply that holds only a claim. On main, a live claim stops none
  of these.
- The job of the row passes its own row until `opened_at` is set or its lease ends.
- A failed read or a row that cannot be decoded blocks. A row of a missing or damaged job is open, so a
  person can release it.
- The time comes from the clock of the database, as for the lease.

A hold does not stop a claim that was live before it. The write of that claim goes on, because a refusal
would lose the state of a complete change.

## Which paths ask

| Path | Store method | Refuses |
| --- | --- | --- |
| Lock of a workspace: TFE route, HTTP backend, rollback | `saveWorkspaceRow` | a new lock |
| Write of a state with no lock | `checkUnlockedWrite` | the declare and the finalize |
| Registration of a claim | `ClaimRegistry` through `ClaimTx` | a new claim, also when no reader of manual locks is set |
| Start of a Pulumi update that changes the stack, with import and restore of a state | `StartUpdate` | the start |
| Delete and force delete of a unit | `refuseDeleteUnderLock` | the delete |
| Undelete | `refuseRestoreUnderLock` | the undelete |
| Dispatch of an apply or a destroy phase | `checkDispatch` | the dispatch; the job waits with the reason `change-hold` |
| Claim of such a phase by a runner | `bindClaim` | the claim, because the dispatch can be older than the hold |
| Rename of a stack | `RenameStack` | the rename, because the import that the Pulumi CLI does next is refused |

A dispatched job has no way back to the queue. When its claim is refused, the claimer gives the operation
back, and the job expires as it does today. The reason of the job names the hold.

A move to another collection keeps the unit ID and the hold, so it goes on. A plan, a preview and each
read go on. A refresh job writes state, so it waits as an apply does.

One table test has a row for each path and for both stores. The table has
also the paths that go on, with the value "allowed". A second test reads `stategate.CheckedPaths` and
`stategate.UncheckedPaths`, and fails for a path that the table does not name. The start of a Pulumi update
is in the second list.

The manual lock is the pattern: its readers sit in the same transactions. The hold does not use its
table. A manual lock has one row for each object, its holder can remove it, and a phase that started
before it passes.

## The release

`POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/change-hold/release`

- It uses the path of the force-unlock of today, and removes the open holds in the last transaction of that
  path. So the state gets a version with a new lineage, and an old saved plan or state file is refused. The
  version is written also when the job left no state lock.
- For a client-encrypted state, the forced-write switch must be on, as for a force-unlock.
- For a stack, it ends the update that the job left as running, and invalidates its lease.
- A state lock of another holder stays.
- `tofu force-unlock` sends no reason. On a unit with an open hold it answers 409 and names the command
  of the release. The force-unlock route of the TFE-compatible API with a reason does the same as the
  release route. The HTTP backend has no field for a reason, so it always gets the 409.
- `pulumi cancel` answers 409 on a stack with an open hold. A normal update keeps its rule.
- The caller names the jobs whose holds were seen. When the list differs from the stored rows, the
  answer is 409 and nothing changes. So nobody releases a hold that they did not see.

## Contract

**Table `change_holds`**, one baseline migration for each dialect:

| Column | Content |
| --- | --- |
| `unit_id`, `cause`, `job_id`, `phase` | the primary key |
| `namespace_id`, `tool` | the owner of the unit |
| `cause` | `end-not-confirmed`; a CHECK holds the list, so a second cause is one more value |
| `operation_id`, `claim_token` | the durable operation and the claim that recorded the start; they give the lease when the job is missing |
| `started_at_ms` | the time of the recorded start |
| `opened_at_ms` | the time when the hold opened, or NULL |
| `reason` | the reason code of the opening, or empty |

A foreign key to `namespaces` only. The row must survive the job and its claims.

**Reason codes:** `lease-ended`, `lease-lost-reported`, `step-not-ended`, `released`, `canceled`,
`reconciled`.

**Release request:** `{"jobs": ["..."], "reason": "..."}`. The reason has 1 to 500 characters.

| Status | Code | When |
| --- | --- | --- |
| 204 | | released |
| 400 | `invalid-body` | no reason, no job, an unknown field |
| 403 | `forbidden` | no `unit:write-forced`; or the caller is not a person |
| 404 | `lock.target-not-found` | the unit does not exist, or the caller cannot read it |
| 409 | `change-hold.changed` | the open holds are not the ones of the request |
| 409 | `change-hold.none` | the unit has no row |
| 409 | the code of the force-unlock | the forced-write switch is off for a client-encrypted state |
| 409 | `change-hold.job-runs` | the job of the hold is still live; the text names the cancel |

**Refused write:** 409 `change-hold.held`. The Pulumi CLI and OpenTofu show the text. It names the unit,
the job and the command of the release.

**Job document:** `outcome` (`succeeded`, `failed`, `unknown`), `outcome_code`, and `change_hold` with
`opened_at` and `reason`, or null. `state` does not change. The unit document has `change_holds`.
A result that the server accepted stays in `outcome`, also when the hold stays.

**Wait reason of a queued job:** `change-hold`.

**Notification:** `job.end-not-confirmed`, severity critical. The key is the job, the phase and the cause,
so each opening gives one event. `job.failed` stays.

**Audit:** the opening (kind change, the server as the subject, with the job and the reason code), the
release (the person, the reason, the jobs), and each refusal of a release (outcome denied). A refused
lock or claim writes the entry that its route writes today for a manual lock.

**CLI:** `opendustpan units release-hold --namespace NAME UNIT_ID --reason TEXT [--yes]`. It shows the
holds first and sends the jobs that it showed.

## Launcher

`leaseLost` comes with the change `launcher-late-result`. This change makes the server read it. The end
record of a step has 128 plus the number of the signal, or -1 when the launcher lost the process. A tool
can return 129 to 159 too, and the server treats that as a signal. That is the strict side. So the launcher
itself needs no change.

## Defense in depth

Each layer refuses alone. One hostile table for each layer:

1. **HTTP.** The body is strict, the reason is checked, the action is `unit:write-forced` on the unit.
2. **Service.** Only the kind person passes. A job token, a service, a workload and an agent get a denial
   with an audit entry, also when a grant gives them the action.
3. **Store.** The release compares the jobs again and refuses a live job. Each write path reads the rows in
   its transaction.
4. **Job.** A dispatch and a claim of a changing phase read the rows, so a tool that never locks is stopped
   too.

A report of a runner can open a hold and can never remove one, except the signed success of the phase
that made the row. `job.CheckSuccess` checks that success against the step records.

## A restore

Open question 2. Both forms fit the table:

| Form | A hold after the backup | A hold released after the backup |
| --- | --- | --- |
| The table is in the backup | is lost: an apply can start on a unit with an unknown change | comes back; a person releases it again |
| The table is a control table that a restore keeps | stays | stays released |

In both forms a restore of today frees each state lock (`internal/store/postgres/restore.go`), so only the
hold can stop the next apply. An earlier design of this work said that a restore keeps the hold. The owner
decides.

## Work of other sessions

- The late window needs the row: it accepts a result only while the row exists and no other claim took the
  phase. During the wait, no runner gets the phase, else the next poll ends the window.
- The claim of the whole workspace at the take can come before or after this change. The rule "covered"
  reads the claims, whoever made them.
- `operation-lifecycle` tasks 1.8, 1.18, 1.22, 1.23 and 1.25 move here in part. Its tasks file names this
  change at each of them.
