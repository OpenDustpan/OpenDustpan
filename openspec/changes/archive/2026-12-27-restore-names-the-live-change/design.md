## Where the live jobs are read

One statement in the transaction of the swap reads each job that is open in the live data and in the restored data. PostgreSQL reads the schema of the old live data before the drop. SQLite reads the attached live database. The result is a local value of one try of the swap. So a second try sets the marks and the counts again, and never adds to them.

A write under the claim of a phase locks the row of its durable operation first. On PostgreSQL the swap holds the lock of that table before the read. So such a write ends before the read, or it waits for the swap. No new lock is necessary.

## What counts as a change

`Job.ChangesNow` is true for a job that is running or canceling in a phase that changes resources, state or the code in git. Maintenance mode needs the same rule for the jobs that it names, so the rule is a method of the job and not a part of the swap.

`job.LiveChange` returns a value for such a job, and for each other open job whose change had begun. An executor can give a write-back back after its commit began. Then the job waits again, but the commit can exist. So the value also holds the branch, and the reason names the branch and the trailer of the job. The server starts no cleanup, because the restored job has no intent. The value names the step that changes resources and had begun, or `commit` for a write-back whose commit had begun. It names no step when the job had recorded none.

A job that waits and began no change, a job that ended and a plan give no value. The reason of the backup stays when it already says that the result is not known.

## The lock

The restore locks the workspace when the change of the job began in the backup or in the live data, or when the live record does not decode. `workspace.RestoreLockCause` gives one text for each of the three. A job that had the phase and no begun step gets no lock, as for the backup: the begin of a step is stored before its process starts. A write-back changes git and gets no lock. When the record in the backup does not decode, its executor is not known. Then a live branch shows a write-back, and each other begun or unknown live change sets the lock.

## Values that nobody can read

The live row is untrusted. `LiveJobs.Add` never returns an error: a row that does not decode, an unknown state and a step name that is not valid give the value "not known". `RestoreMark.Validate` checks the live value at the encode and at the decode, and does not rely on `LiveJobs.Add`.

No structure removes these checks, because the values come from a stored body. The type `LiveJob` has only three fields, and one function makes it from a job.

## The denied entry

The workspace service returns the typed refusal `LockRefusedError` with the lock. `RecordJobUnlockRefusal` writes the entry for a job when that lock is the lock of a restore. Both adapters call it before they answer. The status codes stay 409.

## Contract

A job document gets one optional field in `restored`:

```json
"restored": {"restore": "rst-…", "at": "2026-12-27T01:02:03Z", "stateInBackup": "queued",
  "live": {"state": "running", "step": "apply"}}
```

`live` is absent when the job changed nothing. `step` is absent when no such step had begun. `branch` is there only for the step `commit`. `state` is an open state of a job, or `unknown`. The status codes, the error codes and the authorization do not change.

```go
type LiveJob struct { State State; Step, Branch string }

// ChangesNow reports a running or canceling job in a phase that changes something.
func (j *Job) ChangesNow() bool
// LiveChange returns nil when j ended, or changes nothing now and began no change.
func LiveChange(j *Job) *LiveJob
// Validate returns ErrInvalid.
func (l *LiveJob) Validate() error
func (j *Job) AfterRestore(live *LiveJob) (State, string)
```

The body of a job gets the optional object `live` with `state`, `step` and `branch` in the object `restored`. No table and no column changes.
