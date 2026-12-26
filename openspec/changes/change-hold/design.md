# Design: the change hold

## The idea

No code decides at the end of a job that a hold is needed. The row exists from the recorded start of
the change, and one path of the job ends it. So an end that nobody thought of leaves the hold in place.

| Event | Transaction | Effect on the row |
| --- | --- | --- |
| The begin record of a step that changes resources | the write of the record (`BeginStep`) | insert, one row for each job and phase |
| A signed success of the phase, in time, with no `leaseLost`, when each changing step that began ended by itself | the end of the phase (`effects`) | set `ended_at`, with the end `confirmed` |
| A signed failure, in time, under the same condition | the same | the same |
| A second changing step of the phase | the write of the record | the row stays, and `opened_at` is never cleared |
| Each other end: `leaseLost`, release, takeover, reconcile, the end of a canceled phase | the same, when the path passes there | set `opened_at` and the reason |
| The lease ends, or the job is damaged, and nothing else runs | none | the row blocks by itself (see below); the periodic step opens it |
| The release by a person | its own | set `ended_at`, with the end `released`, the person and the reason; an audit entry |
| The end of a refresh job that succeeded, for the scope of a claim only | the end of the job | set `ended_at`, with the end `refreshed` and the job; an audit entry |

The row is never deleted while the unit exists. So a restore can tell a released hold from one that this
installation never saw. A purge of the unit deletes its rows.

A step ended by itself when its end record has an exit code that is not -1 and not 129 to 159.

The request of a cancel does not open the hold. The phase can still end with a signed success.

**The periodic step.** `Store.CancelDamaged` and the end of the claims by the periodic run do not pass
`effects`. `job.reconcile` does not see a job whose lease ended while no runner polls for it: its query
returns only operations that ended or do not exist. So a schedule `change-hold.open` reads the table, and
opens each row whose job is not live. It writes the audit entry and the notification. The hold blocks
before this step too.

## The scope

The recorded start writes the scope. The transaction reads the state lock and the live claims of the job:

| The job holds | Scope |
| --- | --- |
| the state lock, or an update of a stack | the whole unit |
| only a live claim with a complete address set | that address set, copied into the row |
| nothing yet, a set that is not complete, or a claim that the server cannot decode | the whole unit |

When the job takes the state lock later, the transaction of the lock widens the scope to the whole unit.
The scope never becomes smaller. A tool that locks and writes with only a claim gets no real lock, so its
scope stays the address set.

## When a row blocks

One function answers, in the transaction of the write:

> A row with `ended_at` never blocks. Of the others, a row whose job is not live is **open**. A job is live
> while the lease of the operation in the row is live and `opened_at` is not set.
>
> An open row with the scope of the whole unit blocks each write of the table below. An open row with an
> address set blocks the same writes, with two exceptions: a new claim that shares no address with the set,
> by the overlap rule of the claims, and the state write of a refresh job of the unit that the server started.
> The server reads the operation from the stored job, never from the request.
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
read go on. A refresh job writes state, so it waits for a hold on the whole unit.

One table test has a row for each path and for both stores. The table has
also the paths that go on, with the value "allowed". A second test reads `stategate.CheckedPaths` and
`stategate.UncheckedPaths`, and fails for a path that the table does not name. The start of a Pulumi update
is in the second list.

The manual lock is the pattern: its readers sit in the same transactions. The hold does not use its
table. A manual lock has one row for each object, its holder can remove it, and a phase that started
before it passes.

## The release

`POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/change-hold/release`

- The action follows the scope: `unit:write-forced` when one of the holds is on the whole unit, else
  `unit:manage`. The route declares `unit:read` and the service checks the action for the holds that it
  reads in the transaction.
- For the whole unit, it uses the path of the force-unlock of today, and ends the open holds in the last transaction of that
  path. So the state gets a version with a new lineage, and an old saved plan or state file is refused. The
  version is written also when the job left no state lock.
- For an address set, it changes no state version, because other applies can run at the same time.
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
| `opened_at_ms`, `open_code` | the time when the hold opened and its reason code, or NULL |
| `scope`, `addresses` | `unit` or `addresses`, and the address set |
| `ended_at_ms`, `end_kind`, `ended_by`, `end_reason` | the end: `confirmed`, `released` or `refreshed`; the person or the job; the reason |

The row must survive the job and its claims, so it has no foreign key to them.

**Reason codes of the opening:** `lease-ended`, `lease-lost-reported`, `step-not-ended`, `given-back`,
`canceled`, `reconciled`, `restored`.

**Release request:** `{"jobs": ["..."], "reason": "..."}`. The reason has 1 to 500 characters.

| Status | Code | When |
| --- | --- | --- |
| 204 | | released |
| 400 | `invalid-body` | no reason, no job, an unknown field |
| 403 | `forbidden` | the action of the scope is missing; or the caller is not a person |
| 404 | `lock.target-not-found` | the unit does not exist, or the caller cannot read it |
| 409 | `change-hold.changed` | the open holds are not the ones of the request |
| 409 | `change-hold.none` | the unit has no hold that did not end |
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

1. **HTTP.** The body is strict and the reason is checked. The caller needs `unit:read` on the unit.
2. **Service.** It checks the action of the scope. Only the kind person passes. A job token, a service, a workload and an agent get a denial
   with an audit entry, also when a grant gives them the action.
3. **Store.** The release compares the jobs again and refuses a live job. Each write path reads the rows in
   its transaction.
4. **Job.** A dispatch and a claim of a changing phase read the rows, so a tool that never locks is stopped
   too.

A report of a runner can open a hold. It can end one only with the signed result of the phase that made the
row, and the server compares that result with the step records. A refresh job ends only a hold with an
address set.

## A restore

The table is in the backup. The transaction of the swap sees the rows of the installation (`previous`) and
the rows of the backup (`live`). It writes the result into `live`:

| Key of the row | Result |
| --- | --- |
| the installation has it, open, ended or live | the row of the installation |
| only the backup has it | the row of the backup |

After it, no job of either side is live, so a row that did not end is open. The swap sets `opened_at` with the
code `restored`. A hold of a unit that the backup does not hold stays as a row. It blocks nothing, and it
applies again when a later restore brings the unit back. The result of the restore lists the held units.

A restore of a namespace into the same installation follows the same table.

## Work of other sessions

- The late window needs the row: it accepts a result only while the row exists and no other claim took the
  phase. During the wait, no runner gets the phase, else the next poll ends the window.
- The claim of the whole workspace at the take can come before or after this change. The rule "covered"
  reads the claims, whoever made them.
- ADR 474 records the scope, the restore, the exception for a refresh job and the release route, each with
  the tag "(lead)".
- `operation-lifecycle` tasks 1.8, 1.18, 1.22, 1.23 and 1.25 move here in part. Its tasks file names this
  change at each of them.
