# Write attempts and their deadline

The server stores the content of some writes in the blob store, and the
database row that names the blob decides which write counts. Each write of
this kind is a write attempt. Each attempt writes its blob under a key of its
own, then commits the row that names the blob.

## Writes with an attempt deadline

| Write | Tool | Blob key |
| --- | --- | --- |
| Checkpoint save | Pulumi CLI | `namespaces/<namespace ID>/pulumi/<stack ID>/<update ID>/<sequence>-<attempt ID>` |
| Checkpoint of a journal build | Pulumi CLI | the same key, with sequence 0 |
| Journal batch | Pulumi CLI | `namespaces/<namespace ID>/pulumi/<stack ID>/<update ID>/journal/<lowest sequence ID>-<attempt ID>` |
| Log chunk of a job | all tools | `namespaces/<namespace ID>/job/<job ID>/log/<version ID>/<chunk>-<attempt ID>` |
| Upload of a unit import | all tools | the facts file of the upload version |

## The rule

| Bound | Value |
| --- | --- |
| Attempt deadline: the time from the start of the attempt to the commit of its row | 30 minutes |
| Skew: how far the start time of an attempt can be ahead of the database clock | 2 minutes |
| Grace period: the age of a blob that no row names before a sweep deletes it | 1 hour |

- The attempt starts before the blob write, on the clock of the server
  instance.
- The commit compares the start time with the clock of the database, in the
  transaction of the commit. The clock of an instance does not decide.
- A commit after the deadline fails. The attempt does not count, and the
  server deletes its blob. A retry is a new attempt with a new start time.
- The commit checks the start time after every lock wait of its
  transaction, so a commit that a lock holds past the deadline fails too.
- A sweep takes the time from the clock of the database, not from the clock
  of the instance. When the two clocks differ by more than the skew of
  2 minutes, or when the sweep cannot read the clock of the database, the
  sweep deletes nothing in that run, and the server log tells why. A blob
  for which the blob store gives no modification time is never old.
- A sweep deletes a blob that no row names only after the grace period. The
  grace period is longer than the deadline, the skew and a lease of
  30 seconds. The margin of about 27 minutes covers a difference between the
  clock of the blob store, the clock of the sweep and the clock of the
  database. So a sweep never deletes the blob of an attempt that can still
  commit.

## The wrapped key of an update, a plan or a log

Each update, plan and log has a key of its own. The server stores the wrapped
key in the blob store before the transaction that makes the update, the plan or
the log. This write has the same deadline of 30 minutes, with these differences:

- The start time comes from the clock of the database, before the blob write. So
  no skew is allowed, and a start time in the future is refused.
- The server instance also measures the 30 minutes itself, and the blob write
  must end in this time.
- When the answer of the database proves that the write did not happen, the
  server tries to delete the blob of the key. In all other cases, and when the
  delete fails, the blob stays. No sweep deletes it.

## The sweeps

| Blobs | Sweep | When it runs |
| --- | --- | --- |
| Checkpoints and journal batches of an update | the sweep of the update and the sweep of the stack | after a checkpoint save, and at the start of an update |
| Checkpoint blobs that a later save replaced | the schedule `stack.superseded-checkpoint-sweep` | one time each 15 minutes, on one instance |
| Plans and log chunks of a job | the schedule `job.artifact-sweep` | one time each hour, on one instance |
| Item keys | the schedule `secret.item-key-cleanup`, see [item key blobs and clocks](../guides/s3-blobs.md#item-key-blobs-and-clocks) | one time each 6 hours, on one instance |
| The code of the runner jobs | the schedule `source.sweep` | one time each hour, on one instance |
| Staged files and content blobs of the private registry | the schedule `registry.blob-sweep` | one time each hour, on one instance |

The schedule `stack.superseded-checkpoint-sweep` deletes the checkpoint blob
that a later save of the same update replaced. It deletes a marked blob only
after the grace period of a mark. It keeps a blob that a checkpoint row or a
journal batch row names again. It deletes nothing while a backup or a restore
runs. A delete that fails leaves the blob for the sweep of unnamed blobs. One
run reads the marks page by page and holds one blob delete lease for each
page.

Each run of `stack.superseded-checkpoint-sweep` keeps a record of what it
did:

| Record | Content |
| --- | --- |
| The output of the step of its durable operation | Four counts. `deleted`: the number of deleted blobs. `deletedBytes`: the sum of the sizes that the resolved marks record. `kept`: the number of kept blobs. `failed`: the number of failed deletes. |
| One log line, `superseded checkpoint sweep` | The same counts. The log line names the size `deleted_bytes`. |

`deletedBytes` can count a blob that an earlier run deleted before it stopped.

A run that stops with an error logs the counts of what it did before the
error.

The schedule `job.artifact-sweep` sweeps in three passes: each job that has
not ended, each job whose state changed in the last 25 hours, and a walk over
all jobs, newest first. One run reads at most 2,000 jobs in each pass (10
pages of 200). When one of the first two passes stops at this bound, the audit
entry of the run says `capped at the page limit`, and the next run starts that
pass again from the newest jobs. Only a job that runs writes plan and log
blobs, so an ended job gets about 24 runs after its last blob.

The walk continues where the walk of the run before stopped. The server
stores the ID of the last job that the walk read, and the next walk starts
after it. When the walk reaches the oldest job, the next walk starts at the
newest job again. So the walk reaches each job over a number of runs, also a
job that the first two passes do not reach: a job after the bound of a pass,
or a job that ended before the first run of the sweep. A backup does not hold
the place of the walk, and a restore deletes it, so the next walk starts at
the newest job. When the stored place is not a job ID, the walk starts at the
newest job and the audit entry gives the reason. When the stored place names
a job that no longer exists, the walk ends and the next walk starts at the
newest job.

The sweep keeps these blobs:

- each part of a plan whose row exists, also a plan that a replan or a later claim cleared and
  a reserved plan with no part yet,
- the blob of each chunk that a log version counts,
- each blob younger than the grace period,
- each blob with a key that is not a plan part or a chunk attempt of the job.

Each sweep deletes nothing while a backup or a restore runs, or when it
cannot read the backups registry. It reads the registry again before each
delete. A failed read of the rows of a job deletes nothing for that job.

Each run of `job.artifact-sweep` keeps a record of what it did:

| Record | Content |
| --- | --- |
| The output of the step of its durable operation | The number of jobs, of deleted blobs, of unknown blobs and of failed jobs. The full key of each deleted blob, at most 1,000 keys. `truncated` is `true` when the run deleted more. `skipped` gives the reason when the run deleted nothing. `walkFrom` is the place where the walk started and `walkNext` is the place that the run stored. An empty value means the newest job. `walkRestarted` gives the reason when the walk could not use the stored place. |
| One audit entry in the scope `@server` | The action `job:artifact-sweep`, the object `job.artifact-sweep` and the counts. The reason is `unnamed job artifact older than the grace period: N jobs swept, N blobs deleted, N kept unknown, N jobs failed`, where each N is a count. A run that reached the page limit adds `, capped at the page limit`. A run that swept adds `, walk from P, next place Q`. P is a job ID or `the newest job`. Q is a job ID or `none, the next walk starts at the newest job`. When the walk could not use the stored place, the run also adds `, walk started again:` with the reason. A run that deleted nothing has the reason `deleted nothing:` with the reason of that run. The entry names no blob key. |
| One log line, `job artifact sweep` | The same counts. |

A blob that the sweep keeps because its key is not a plan part or a chunk
attempt, or because the blob store gives no modification time for it,
counts as unknown.

The schedule `source.sweep` deletes the code of runner jobs that no job needs.
The server keeps the code of one commit as a snapshot. The sweep first deletes
each snapshot 7 days after the end of the last job that names it. A job that
waits for an approval is not at its end, so its code stays. The sweep then deletes the blobs that belong to no snapshot, for
example after a restore. It does this for one snapshot ID when its newest blob
is older than 7 days.

The sweep acts as `housekeeping:source-sweep` and needs the action
`server:sweep-source` on the installation. Without the grant, it deletes
nothing and writes an audit entry with the outcome `denied`. It deletes
nothing in maintenance mode, while a backup or a restore runs, or when the
clocks of the server and the database do not agree.

One run takes at most one minute, because other schedules of the instance wait
for it. The next run goes on. The snapshots have at most half of this time, and
each part of the run starts at a random ID. So a delete that fails at each run
does not stop the others for ever, and several runs together reach all blobs of a
namespace that is too large for one run. When three deletes in
a row fail, that part of the run ends. The output says so in `skipped`.

After a restore, a namespace that is newer than the backup does not exist. The
sweep does not delete the blobs of that namespace. They stay in the blob store
under `namespaces/<namespace ID>/`.

Each run of `source.sweep` keeps a record of what it did:

| Record | Content |
| --- | --- |
| The output of the step of its durable operation | `snapshots`: the number of deleted snapshots. `orphans`: the number of snapshot IDs with no snapshot whose blobs the run deleted. `blobs`: the number of deleted blobs. `unknown`: the number of blobs that the run kept because it does not know their key or their time. `failed`: the number of snapshot IDs that the run could not delete, and of namespaces that it could not list. `snapshotIDs`: the deleted IDs, at most 1,000. `truncated` is `true` when the run deleted more. `skipped` gives the reason when the run stopped early. `principal`: the subject that the run acted as. |
| Audit entries for each deleted snapshot ID, in its namespace | The action `source:sweep` and the snapshot ID. The server writes the entry before the first delete. If it then cannot delete all blobs or the record, it writes a second entry with the outcome `failure`. The next run tries again and writes a new entry. |
| One audit entry in the scope `@server` | The action `source:sweep`, the object `source.sweep` and the counts. The outcome is `failure` when `failed` is not 0. |
| One log line, `source sweep` | The same counts. |

The schedule `registry.blob-sweep` deletes the files of the private registry
that nothing uses. It covers providers, modules and Pulumi plugins, in each
namespace:

- a staged file that is 24 hours old,
- a content blob that is 24 hours old and that no release names, for example
  the copy of a publish that failed.

The age is the time since the blob store wrote the file, on the clock of the
database. No setting changes the 24 hours. The grace period of 1 hour of the
other sweeps does not apply.

The sweep keeps these files:

- each file that a release names, also a release that is deprecated, yanked or
  revoked, and a release whose row is damaged,
- each content blob that a publish holds, for at most 30 minutes,
- each file younger than 24 hours,
- each file for which the blob store gives no modification time, and each file
  with a key that the registry does not write. These files count as unknown.

One read gives the names of the releases for each page of files. Before each
delete, one transaction checks the names and the holds again and writes the
audit entry of the delete. It also takes a hold on the content blob, so that no
publish uses the blob while it goes away. The hold ends when the blob store
reports the delete. When the blob store does not report it, the hold ends after
1 hour, and a later run tries again. A publish of the same content waits up to
5 seconds for the delete, and then answers 503 `registry.publish-busy`.

A run stops at the next file or the next namespace after 30 minutes. It stores
the last file that it read, or the end of the last namespace that it left, and
the next run continues after this place. When another instance takes over the
run, the first instance deletes nothing more. A run deletes nothing while a
backup or a restore runs, and nothing in maintenance mode. An error in
one namespace does not stop the sweep of the others. The run ends with that
error, and the server tries it again. It tries a run up to 5 times, and each try
after a complete walk starts at the first namespace.

The principal `housekeeping:registry-sweep` needs `server:sweep-registry` on
the installation. A refusal gives a server audit entry with the outcome
`denied` and deletes no file.

Each run of `registry.blob-sweep` keeps a record of what it did:

| Record | Content |
| --- | --- |
| The output of the step of its durable operation | The counts `namespaces`, `stagedDeleted`, `contentDeleted`, `inUse`, `unknown` and `failed`. `deletedKeys` lists at most 1,000 keys, and `truncated` is `true` when the run deleted more. `skipped` gives the reason of a run that stopped early. `held` is `true` when a backup, a restore or the maintenance mode stopped the run. `bounded` is `true` when the run used its 30 minutes. `from` and `next` are the places where the run started and stopped. `principal` names the caller. `stopped` marks an error. `restarted` means that the stored place was damaged and the walk started again at the first namespace. |
| One audit entry in the scope `@server` | The action `registry:sweep`, the object `registry.blob-sweep` and the counts. The outcome is `failure` when the run ended with an error. It is `failure` when the two clocks did not agree, or when the server could not read the clock of the database. It is also `failure` when a namespace failed before a hold or the time bound stopped the run. |
| One audit entry in the namespace for each delete | The action `registry:sweep-delete`, the key of the file and the reason. The entry records permission to delete the file. The delete can still fail. Check the failed count of the run. |
| One log line, `registry sweep: deleted the files that no release names` | The same counts. |
| The metrics `dustpan_registry_sweep_deleted_total` and `dustpan_registry_sweep_last_run_time_seconds` | The number of deleted files by kind, and the time of the last completed run on this instance. |

To find why a file stays, read the last audit entry with the action
`registry:sweep`. It gives the reason when a run stopped early, and the number
of files that the run kept as unknown or could not delete.

## The answer of the Pulumi Cloud-compatible API

A checkpoint save or a journal batch past its deadline answers 503 with the
code `update.attempt-expired`. The Pulumi CLI sends the request again, and
the new attempt has a new start time. The server records a journal batch that it
refuses this way against its update, with the status 503.

The create of an update whose key passed its deadline gives the same answer. The
Pulumi CLI does not send this request again: the command fails, and you run it
again. If the first create did commit, its update never starts and holds no lock.

## When you see the code

The code tells you that one request took more than 30 minutes from its start
to its commit. Examples are a long pause of the server process, a network
partition to the database, or a database that is very slow. Find the cause
in the server log and in the metrics of the database.

Keep the clocks of the server instances and of the database in sync, for
example with NTP. An instance with a clock more than 2 minutes ahead of the
database gets the same refusal for each write in the table of the writes with
an attempt deadline. The key of an update, a plan or a log does not use the
clock of the instance for its start time.
