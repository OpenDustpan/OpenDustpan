# Backup, restore and upgrade

This guide shows how to back up a whole installation, check the backup, restore it, and upgrade the server. The end-to-end suite ran each command in this guide on SQLite and on PostgreSQL.

A backup covers the whole installation. It holds the SQL data with the blob content that the data names. A backup holds no key-encryption key.

The commands are the same for both databases. The server chooses the database: SQLite is the default, and `serve --database postgres://...` selects PostgreSQL. A URL with a password goes in `DUSTPAN_DATABASE` instead, because serve refuses a password in the flag. A backup of one database restores into the other. Section "Restore a backup" gives the rule.

## Back up the installation

Set a backup target on the server. Use the flag or the variable. An empty target means the server takes no backup.

```sh
./bin/opendustpan serve --backup-target dir:/var/backups/dustpan
```

```sh
DUSTPAN_BACKUP_TARGET=dir:/var/backups/dustpan ./bin/opendustpan serve
```

The target holds the layout that the next section describes. The server writes the manifest last. A backup holds OpenTofu state that the server encrypted. Protect the target. Use a directory that only the server owner can read.

Start a backup with the backup command. It calls the server and waits until the backup leaves the running state. The token comes from `DUSTPAN_ADMIN_TOKEN` or from the file in `DUSTPAN_ADMIN_TOKEN_FILE`. It never comes from a flag.

```sh
opendustpan backup --server https://dustpan.example --ca-file ca.pem
```

The command takes only `--server` and `--ca-file`. The command prints the backup ID, the state, the SQL size and the claim expiry count. It also prints the number and total size of copied registry release files. It then prints two warnings. Against a local server the output reads, for example:

```text
backup bkp-opx3krqgb4d7iqglf5gq succeeded (SQL 163840 bytes)
claim expiries: 0
claim expiries with a live process since the last recorded step: 0
registry files: 3 files, 1024 bytes
A backup cannot decrypt secrets without DUSTPAN_KEY_ENCRYPTION_KEY.
A backup holds OpenTofu state that the server encrypted: protect the target.
```

A backup of an installation with no registry release prints `registry files: 0 files, 0 bytes`.

The two warnings name two risks. Without the key-encryption key, the backup keeps secrets unreadable. It holds OpenTofu state that the server encrypted, so protect the target. Only one backup runs at a time. A second start while one runs answers 409 with the code `backup.already-running` and the ID of the running backup. The server continues that backup on its own, so do not start again. Read its state with `GET /api/dustpan/v1/backups/{id}`.

If the command cannot read the state of a backup that started, it names the backup ID. The server continues the backup on its own. Do not run the command again. To read the state of the backup, send `GET /api/dustpan/v1/backups/{id}`.

A backup keeps running when you start or restart a server process, or when you update the server processes one at a time. After a clean stop, another worker can take the released claim at once.
After a kill, another worker can take the claim when its 30-second lease ends.
The new worker can reuse blob copies that match the manifest.
It writes table files under a separate prefix when it repeats the copy. Any server process answers the state of the backup. A backup that fails ends as `failed` with the error text. Give each database its own backup target, also a copy of a database. When the target already holds a `live.json` of the same backup, the server deletes nothing there. The backup then ends as `failed` with the text `the target already holds a live pointer of this backup`. This can also happen after you put an older state of the database back.

A backup holds the state of a deleted stack or workspace until somebody purges it or its retention period ends. After a restore you can bring it back, as [Deleted units](deleted-units.md) shows. An error at the state of a deleted workspace names it with its name before the delete.

Keep `DUSTPAN_KEY_ENCRYPTION_KEY` apart from the backup target. A backup never holds the key. A lost key still means lost secrets and lost OpenTofu state. Without the key the server cannot open secret values or OpenTofu state after a restore.

The target can also be S3-compatible storage. Set the credentials in `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and, for temporary credentials, `AWS_SESSION_TOKEN`. Set `--s3-endpoint` for a server other than AWS.

```sh
./bin/opendustpan serve --backup-target s3://dustpan-backups/prod --s3-endpoint https://s3.example
```

An S3-compatible target holds each object with a limit of 5 GiB. Each table file is one object. A table file above 5 GiB fails the backup. The error says that the table file is over the target limit, with its size and the limit. It does not name the table.

## Layout of a backup

A backup is a set of objects under the target:

- `backups/<id>/<attempt>/manifest.json` describes the backup. The write step writes it last of its run. A backup without a manifest in its attempt directory is not complete.
- `backups/<id>/<attempt>/sql/<table>.jsonl.gz` holds the SQL data. There is one file for each table of the installation. Each file is gzip-compressed JSON Lines: one row for each line, with one member for each column.
- `backups/<id>/live.json` names the live attempt. The finish step writes it after Check and before the fenced commit. A read, a check and a restore use only the directory that it names. A backup with no `live.json` is not complete.
- `blobs/<key>` holds each blob that the SQL data names. Examples are OpenTofu state versions and Pulumi checkpoints. Other examples are job plan parts, job log chunks and registry release files.

The manifest records the backup format (`format`: 3) and the SQL format (`sqlFormat`: `portable`). It records the database that wrote the backup (`dialect`) and the schema version. It also records the primary installations and the wrapper IDs. It records the kind of the installation that wrote the backup (`installationKind`: `dev` or `production`). The server reads the kind from its own database. A backup of another format number is not valid, and neither is a manifest with no kind or with an unknown kind.

For each table file, the manifest has one entry in `sqlFiles`. The entry names the file, its columns, its row count, its size and its SHA-256. The manifest also records each blob with its key, size and MD5. The backup copies each file of a release under `blobs/namespaces/<namespace ID>/registry/sha256/<hash>`. The manifest names each copied file in a `registryFiles` part for its namespace. Each part holds a `version` field and one entry per unique file. An entry names the SHA-256 key, the size in bytes, and the release and the version that name the file. Two releases that name the same file share one entry and one stored copy. The backup checks the SHA-256 of each file after the copy.

The publish path limits each file of an upload to 512 MiB and the sum of the files of one release to 2 GiB. These values are fixed in the server.

The server copies a blob only when the SQL data holds its size and its MD5. It checks the copy against these values. A row can name a blob without them, for example a row that an earlier version of the server wrote. The server does not copy that blob. It lists the key in the optional `unverified` list of the manifest and writes a warning to the server log.

Registry release files follow a stricter rule. A published release that names a file its row holds no size and MD5 of stops the backup. A file hash outside 64 lowercase hex characters stops it too. The error names the release, the version and the SHA-256 key. A file that the blob store cannot read stops the backup the same way. A copy whose bytes do not match its SHA-256 key stops it too. The failed backup writes no manifest and no `live.json`, so no read, check or restore uses it. The table files that the run wrote stay in the target under `backups/<id>/<attempt>/sql/`. The CLI prints the failure, and then the warnings about the key-encryption key and about the OpenTofu state. To find a missing blob, run `opendustpan store check --target blobs`. Fix the blob store or the row, then run `opendustpan backup` again.

### Find out why a backup failed

`GET /api/dustpan/v1/backups` lists the backups, the newest first. The first item shows the state of the last backup in `state`, `endedAt` and `error`. The error names the step that failed and, when the server knows it, the object. For a workspace it gives the namespace and the name, and says if a person deleted it.

The server log has one line `backup failed` for each failed backup, with the fields `backup`, `cause`, `error` and `detail`. The metric `dustpan_backup_failures_total` and the audit entry have the same cause. The [observability guide](observe.md#alerts-for-backups) has the alert rules.

| Cause | What failed | What to do |
| --- | --- | --- |
| `state-unreadable` | The server cannot open an OpenTofu state. | Check the key-encryption key, then the blob that the error names. |
| `blob-missing` | The data names a blob that the blob store does not hold. | Run `opendustpan store check --target blobs`. |
| `blob-damaged` | The bytes of a blob do not match the data. | Run `opendustpan store check --target blobs`. |
| `blob-store` | The blob store did not give a blob. | Check the blob store and its access. |
| `data-removed` | A purge deleted a workspace while the backup ran, after the backup read the data. The backup cannot open its state without its data key. | Run `opendustpan backup` again. |
| `database` | A read of the database failed. | Check the database. |
| `target` | A write to the backup target failed. | Check the target, its access and its free space. |
| `refused` | The data breaks a rule of a backup, for example a limit. | Read the error. It names the rule. |
| `stopped` | The backup stopped before it ended, for example after a cancel. | Look for a stop of the server in the log. |
| `other` | The server does not know the error. | Read the field `detail` of the log line. |

A failed backup does not stop the next one. When the cause is gone, run `opendustpan backup`, or wait for the schedule.

### What a restore needs from the list of unverified blobs

A restore accepts a backup only when the `unverified` list names every blob that the SQL data names without these values. A backup that does not list such a blob lost its content. The restore then stops with the text `backup is incomplete: the data names <number> blobs that the backup does not hold`. The live data stays as it was.

The server refuses a backup when its data names more than 10000 such blobs. It writes no manifest, so no restore applies the backup. The failed row and the server log name the count and the limit. The count points to rows without the size and the MD5 of a blob. Such rows can come from an earlier version of the server. Run the backup again after those rows hold their values, or after the server no longer holds them. No setting changes the bound. The answer of `GET /api/dustpan/v1/backups/{id}` shows it as `unverifiedKeyLimit`. The same answer shows the count of the unverified keys of the manifest as `unverifiedKeyCount`. The code `backup.too-many-unverified` carries the count and the limit as its arguments.

The server refuses a backup when one registry file is larger than 512 MiB. A restore refuses the same size, so such a backup would never restore. The registry files of a namespace together have no limit. A backup and a restore copy each file as a stream and hold no whole file in memory. The server checks the sizes before it copies a blob and before it writes the manifest, so no manifest exists for the refused backup. The failed row names the release, the version, the size and the limit. The publish path has the same limit, so a release from this server never holds such a file. No setting changes the limit. The code `backup.registry-files-too-large` carries the size in bytes and the limit in bytes as its arguments.

A restore does not apply the bound. A manifest with more unverified keys than the bound restores as before. Such a manifest can come from an earlier version of the server. The restore checks the same rule: the list must name every blob that the data names. The audit log then holds one entry with the count and the limit.

The table files use one encoding for both databases. A backup of SQLite restores into PostgreSQL, and a backup of PostgreSQL restores into SQLite.

## Check a backup

Check a backup with the check command. It asks the server to check the backup in its configured target. The check reads the manifest, every table file and every blob, and compares each object with the size and checksum that the manifest names. It also compares the totals of the manifest with its `sqlFiles` entries. `sqlSize` must equal the sum of the file sizes, and `sqlSha256` must equal the SHA-256 of the entries. Each value of `rowCounts` must equal the row count of the entry of its table. The token comes from `DUSTPAN_ADMIN_TOKEN` or from the file in `DUSTPAN_ADMIN_TOKEN_FILE`. It never comes from a flag.

```sh
opendustpan backup check --server https://dustpan.example --ca-file ca.pem --backup bkp-aaa
```

The command takes only `--server`, `--ca-file` and `--backup`. A complete backup prints `backup bkp-aaa is complete` and exits with status 0. A broken backup exits with status 1 and names the first missing object by key, or the total that does not match. The error tells you to run `opendustpan backup`, which makes a new backup.

`backup check` checks only a backup that this installation made: it reads the record of the backup in the database. A backup that you copied to the target of another installation has no record there, and `backup check` answers `404 Not Found: backup not found`. The error then tells you to set `--backup` to an ID that `opendustpan backup` printed. To check such a backup, run `opendustpan restore --backup <id> --check-only`. It runs the same checks on the target and changes no data.

The backup report and `backup check` print the count as `claim expiries: N`.
A failed check prints the line before the error.
The status and check APIs return the count in the field `expiryCount`.
It counts how many times a worker took over the backup after a claim expired and its process stopped.
The next line and the field `livingExpiryCount` count the claims that expired since the last recorded step while the process lived.
A recorded step sets this count to 0. At 20, the backup ends failed, and the error names the step. The answer then still shows 20.
A backup can also hang with a count of 0. See [A step that does not end](several-instances.md#a-step-that-does-not-end).
On PostgreSQL, a backup ends failed when the target takes no data of a table file for 15 minutes. The error says that the target took no data. The server does not try again. Check the target, then start a new backup. No such bound applies to SQLite or to the copy of the blobs.
A clean stop releases the claim and does not increase the count.
A backup without an operation has zero recorded expiries.

The check also reads each row of the `jobs` table of the backup, with the same rules that a restore applies. A row is damaged when its body does not decode or when a value of its body is not valid. A row is also damaged when its body names another namespace or another unit than the row. A row is also damaged when its namespace is not in the backup. The check stops at the first damaged row and names it with the job ID, the unit ID of the row and the reason:

```text
damaged job job-dmg1 of unit ws-1: the body is not JSON: backup data is corrupt
```

A restore refuses the same backup with the same text, with or without `--check-only`, and changes nothing. The server that made the backup still holds the damaged row. While the job is not ended, a second backup holds the damaged row too. The command `opendustpan backup` succeeds for such a backup, and only the check and the restore refuse it. So run `opendustpan backup check` after each backup. To get a backup that restores:

1. Find each damaged row in the list of jobs of the namespace. See [Damaged jobs](jobs.md#damaged-jobs).
2. Cancel each damaged job on that server with `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/cancel`. The server ends the damaged job with the state `failed`.
3. Run `opendustpan backup` again, and restore the new backup. Or restore another backup.

A backup leaves out the body of a job that ended and whose row the server cannot read. It never leaves out the body of a job that did not end, and it never leaves out state. The backup keeps the ID, the unit, the state and the times of the job. The job history of the restored installation then still has the line of the job. The job stays a damaged job there, with the reason `a backup left out the body, because the server could not read it`. The check and the restore still refuse such a line when its job ID or its unit ID is not valid. The original row stays as it is on the server that made the backup. If you need its text, copy the row from that database before you delete the installation.

A newer version can write a value that an older version does not know. The older version then cannot read the job. During a rolling deploy, a server of the older version can run the backup. It then leaves out the body of such an ended job. The reason then starts with `the body holds a value that this version does not know` or `the body holds a unit reference that this version does not know`. It tells you to run the backup again. The row on the server stays as it is. Run `opendustpan backup` again when each server has the new version. Do not use the first backup as a complete one.

The backup, the check and the restore each name every such job:

```text
warning: the backup left out the unreadable record of ended jobs: job job-dmg1 of unit ws-1 in namespace acme, failed at 2026-12-01T10:00:00Z (the body is not JSON)
```

- `opendustpan backup`, `opendustpan backup check` and `opendustpan restore` print these lines.
- The field `leftOutJobs` of the manifest, of the check answer and of the restore answer holds the count and the jobs. It lists at most 1000 jobs, each with the reason. The manifest is a file in the backup target. Only a check or a restore proves the list, because they compare it with the rows of the backup. The rows do not hold the reasons, so nothing proves a reason. The commands, the check answer and the restore answer show a text that the server does not know as `a reason that this version does not know`. The restore answer also has the warning `jobs-left-out`.
- The audit log of the installation has entries for the backup and for the restore that name the jobs. A restore with `--check-only` writes no such entry.

A backup that is still running, or that ended with an error, is not corrupt. For such a backup, the command prints the text that says so, and exits with status 1.

## Restore a backup

Restore loads a backup from the configured backup target into the running
installation. Restore is an API operation. The server runs these steps in
this order: it stages the backup and checks it, enters maintenance mode, backs
up the live data, copies the blobs, and swaps the staged data into the live
data. The restore state is `checking` until the backup of the live data starts,
and then `applying`, so maintenance mode is on for a time while the state is
still `checking`. Use the same key-encryption key and the same schema version as the backup
source. The database may differ: a backup of SQLite restores into PostgreSQL
and a backup of PostgreSQL restores into SQLite.

> **Warning:** Do not restore a backup of a test copy into the installation
> that the copy came from. If a stack or a workspace was purged in the copy, the
> server deletes all its stored content here too. It does this 24 hours after the
> purge in the copy, so it can start directly after the restore. The restore does
> not tell you about it. If you restored such a backup, restore the automatic
> backup that the server made before the restore.

**Before you restore a copy into a second installation:** the copy has the Git
host connections of the first installation, so it can clean up after the
write-backs of the first installation. It then closes a good review request that
waits for its merge, and deletes the branch. This occurs for a job whose commit
had started when the backup was made. It also occurs later, when a job that waits
in the copy for its merge reaches its time limit. To prevent this, do these steps
in the second installation:

1. Enter maintenance mode before the restore. The mode stays on after the
   restore, and the cleanup waits while it is on:

   ```sh
   curl -X POST -H "Authorization: Bearer $DUSTPAN_ADMIN_TOKEN" \
     https://dustpan.example/api/dustpan/v1/maintenance/enter
   ```

2. Restore the backup.
3. In each namespace, revoke the grant of `housekeeping:write-back-cleanup`. The
   list of the grants shows it with the role `housekeeping-write-back-cleanup`.
   This works in maintenance mode:

   ```sh
   curl -H "Authorization: Bearer $DUSTPAN_ADMIN_TOKEN" \
     https://dustpan.example/api/server/namespaces/<namespace>/grants
   curl -X DELETE -H "Authorization: Bearer $DUSTPAN_ADMIN_TOKEN" \
     https://dustpan.example/api/server/namespaces/<namespace>/grants/<grantID>
   ```

4. Leave maintenance mode (see
   [Console sessions after a restore](#console-sessions-after-a-restore)). The
   cleanup then calls no Git host, and the field `cleanup` of each such job says
   that the grant is missing.

The copy then cleans up after none of its write-backs. To start the cleanup
again, grant the role again (see
[Housekeeping principals](../explanation/housekeeping-principals.md)).

| Restore error | Cause | What to do |
| --- | --- | --- |
| `backup data is corrupt` | A housekeeping principal is missing, deleted or has a different identity. An unknown built-in principal or reserved ID also causes this error. | Restore an unchanged copy that has all the built-in housekeeping principals. |

The server checks the staged principals before maintenance mode and again before the swap.
If either check fails, the server does not swap the staged data into the installation.

Run the restore command. It calls the server and waits until the restore
leaves the running state. The token comes from `DUSTPAN_ADMIN_TOKEN` or from
the file in `DUSTPAN_ADMIN_TOKEN_FILE`. It never comes from a flag.

```sh
opendustpan restore --server https://dustpan.example --ca-file ca.pem --backup bkp-aaa
```

The command takes only `--server`, `--ca-file`, `--backup`, `--check-only` and `--force`. It takes no `--from`, `--database`, `--blob-dir` or `--blob-store`: the server restores from its own `--backup-target` into its own stores. The command prints the restore ID, the state, and the backup taken before
the restore. Against a local server the output reads, for example:

```text
restore rst-qvxfikelldws37gdzxwg succeeded (SQL 163840 bytes)
backup before restore: bkp-cnsz7imkyfh4mcrk5n3z
```

It ends with `restore rst-aaa succeeded`. Only one restore runs
at a time. A second start while one runs answers 409.

A second restore start while a restore runs answers 409 with the code `restore.already-running` and the ID of the running restore. Read its state with `GET /api/dustpan/v1/restores/{id}`. A start for a backup that is still running answers 409 with the code `backup.still-running`. A start for a backup that ended with an error answers 409 with the code `backup.ended-failed`. Each answer has a text that names the state. A start for a backup ID that the server does not know answers 404 with the text `backup not found`. A backup that has no record on this installation starts when the target holds its live pointer. Use this to restore into a new installation. If the target holds a live pointer that the server cannot read, the start is refused and makes no restore. Each refused start writes an audit entry of the action `server:restore` with the outcome `denied`, or `failure` for a server error. The entry names the backup when the request holds a valid backup ID.

The server answers the start with 202 and the restore ID. A `worker` process
runs the restore in steps, and records the result of each step in the
database. Run at least one `worker` process. When no worker claimed work for
2 lease periods, the start answers 503 with the error code `worker.absent`. When the
process that runs a restore stops, another worker continues the restore after
the lease ends. The [several instances guide](several-instances.md) gives the
steps.

The worker that runs a restore renews the claim of the restore while it works. The lease of the claim is 30 seconds, and no setting changes it. The swap copies the durable operations and their steps of the live data in two passes. The first pass copies all of them before the swap locks the durable control tables, and a renewal does not wait for it. The second pass copies only the rows that changed after the first pass. During the swap on PostgreSQL, a renewal waits from the lock of the durable control tables to the end of the swap. In that time the swap runs the second pass, copies the other control tables, applies the revocations again and fences the namespaces. On SQLite, a renewal waits from the second pass to the end of the swap. A renewal can fail, for example when the database does not answer or the swap holds the lock for too long. Then the worker stops the step and gives the claim back before the lease ends. The worker log then has a WARN entry `durable operation claim renewal failed`, with the operation ID, the kind `restore`, the attempt and the owner. When another worker took the claim, the entry is `durable operation claim lost; another instance can own the operation`. The restore keeps its state, for example `applying`, and `GET /api/dustpan/v1/restores/{id}` shows it. A worker then claims the restore again and runs the stopped step again from its start. The swap is one database transaction, so a stopped swap rolls back and changes no data. Do not start the restore again.

A swap rolls back at most 3 times. Each try of the swap step counts one try on the restore row before it swaps. When a swap rolls back for the first time, the audit log gets the entry `restore <id> swap rolled back and did not change the live data; the swap tries again, at most 3 rollbacks`. At each later try, the worker log has a WARN entry `restore swap tries again after a rollback` with the count. After the third rollback, the restore ends `failed` before it swaps again. Its error is `restore swap rolled back 3 times; the live data did not change; see the restore guide`. The audit log gets the entry `restore <id> swap rolled back 3 times; the restore ends failed and the live data did not change`. The live data stays as it was before the restore. Before you start a new restore, find the cause in the worker log. For example, the database did not answer, or the swap held its lock for longer than the lease. Then run `opendustpan restore` again.

Before the restore changes data, it takes a backup of the live data, the backup before restore. The worker that runs the restore also runs this backup, under a claim that the start of the backup takes. Another worker continues this backup only when that claim ends or expires. This backup checks each live blob against the size and MD5 in its own live row. When a live blob is absent, or its bytes have another size or MD5 than its row, the backup does not stop. It records the blob in the `damaged` list of its manifest. Each entry has the key, the state (`missing` or `damaged`) and the reason (`absent`, `size`, `checksum` or `sealed`). It also has the size and MD5 of the live row. The backup holds no copy of these blobs. This rule covers every file of the blob store that the data names. These files are state, checkpoints, update journals, item keys, plans, job logs and the files of registry releases. The backup also compares a registry file with the SHA-256 in its key. A file that does not match goes in the list with the reason `checksum`. A backup that you start with `opendustpan backup` still stops at each of these files. Sealed OpenTofu state that does not open goes in the list too, with the reason `unopened`. Damaged bytes cause it, and so does a wrong key-encryption key. Every other read error stops the backup and the restore. When the backup finds missing or damaged blobs, the audit log holds one entry with the counts and the first keys.

Blobs are write-once. A restore adds keys and never writes over a live blob. So the restore stops before it changes any live data in these cases:

- The backup before restore found a live blob whose bytes do not match its record or do not open. The text names the count and the first keys. It says that the restore changed no live data. Fix the files as [this section](#fix-live-files-with-wrong-bytes) says, then run `opendustpan restore` again.
- The backup before restore found more live blobs missing than the bound allows. The bound is more than 10 blobs. It is also more than 20 percent of the blobs that the live data names, when more than 1 blob is missing. So one missing blob never stops a restore. A store with every blob missing stops it when the live data names more than 1 blob. When the live data names 1 blob and it is missing, the restore goes on and writes it. Many missing blobs point to a blob store setting that names another directory, bucket or prefix, not to lost blobs. The text names the count and the bound. Check the blob store setting of the server with `opendustpan store check --target blobs`, then run `opendustpan restore` again.

`opendustpan restore` prints this text and the next step. It does not tell you to run the same restore again before you put the good bytes back or change the blob store setting.

When the command cannot read a restore that started, for example while the database of the server is not available, it names the restore ID. The server resumes the restore on its own, so you do not run it again. Read its state with `GET /api/dustpan/v1/restores/{id}`.

Each of these texts starts with the lost state, when there is any: missing state first, then state with wrong bytes. It names the first 3, and `preBackupFound` names more.

Each of these stops has an error code in the restore answer (`errorCode`): `restore.live-blobs-damaged` or `restore.live-blobs-missing`. `opendustpan restore` chooses its next step from the code.

A restore always takes a new backup before restore. A pre-backup ID can name a backup that exists, or a backup that another restore started. Then the restore stops before any live change with the code `restore.pre-backup-foreign`. Run the restore again.

When this backup fails, the restore stops before any live change with the code `restore.pre-backup-failed`. Its error text gives the cause of the failed backup and says that the live data did not change. Look for the cause in the table, end it, run `opendustpan backup` until it succeeds, then run the restore again.

A step of a restore can fail to end while the process that runs it lives. After 20 claims that expired in this step, the server ends the restore failed. The code says what is live:

| Code | Live data | What to do |
| --- | --- | --- |
| `restore.stuck-step` | The data from before the restore | Run the restore again |
| `restore.data-not-checked` | The restored data, and nothing checked it | Run `opendustpan backup` and `opendustpan backup check`, or restore the backup before restore |
| `restore.data-live` | The restored data, and the restore checked it | Do not run the restore again |

With `restore.data-not-checked`, the installation stays in maintenance mode.
The maintenance answer names the same restore with `restore.data-unchecked`.
See [A restore that failed after the swap](#a-restore-that-failed-after-the-swap).
With `restore.data-live`, the server leaves the mode that the restore entered,
unless a change of the audit chain waits. When that change ends, an
administrator must leave the mode.

The audit log holds an entry for the end of each failed restore. Before the swap and at `after-apply`, the server writes the end and its entries in one transaction. When the database is too slow or full for that write, the server tries again as a counted failure. At the last of 5 attempts it writes the end without the entries. The log then has the line `audit append failed`. After the swap, the report of the restore also has the warning `audit-append-failed`.

No setting changes the bound. The answers of `POST /api/dustpan/v1/restores` and `GET /api/dustpan/v1/restores/{id}` show it as `missingBlobLimit`, with `count` (10), `percent` (20) and `percentAbove` (1).

For each blob of the backup, the restore does one of these:

- The key is absent from the blob store of the server: the restore writes the blob.
- The key holds the bytes of the manifest: the blob stays as it is.
- The key holds other bytes: the restore stops and writes nothing over them. These bytes matched their live row, so they are live data that is newer or different. The restore then fails with the text `live blob "<key>" has other bytes than backup bkp-<id>, and the restore does not overwrite it`, and the audit log holds an entry that names the key. `--force` does not change this.

Each registry release file of the backup goes through the same write-once rule, keyed by its SHA-256 content key. The restore reads every named file from the backup target and checks each copy against its SHA-256 key before any registry file becomes visible. A file that the backup does not hold, or whose bytes do not match its key, stops the restore before it writes any registry file. Only a file in the `damaged` list of a backup before restore does not stop it. The error names the SHA-256 key and the command `opendustpan backup`. A live file that already holds the key with other bytes stops the restore. The error names this live file, because the file of the backup is good. Move the live file away, keep it, and run the restore again.

When a read or a write of a registry file fails for a time, the server tries the step again. A restore ends after 5 failed attempts. The complete files stay, and the next attempt checks them and copies only the rest. When the copy of the registry files ends the restore, the server deletes the files that the last attempt wrote. A file from before the last attempt stays, because the server cannot know whether the restore wrote it. When an earlier attempt ran and the live store held at least one of the files, the server log has a warning with their count. After a cancel or a stop of the server, the complete files stay too. The live data does not refer to a file that no release names.

A restore that went on after the backup before restore found missing blobs succeeds with the warning `missing-live-blobs`. The answer of `GET /api/dustpan/v1/restores/{id}` has `preBackupFound`. It holds the count of blobs that the live data names (`named`), the counts `missing` and `damaged`, and the first 10 keys (`keys`). It also holds the first 100 files (`files`), with lost state first. Each file has its key, its state, the reason and a text. The text names what the file holds, for example the workspace or the stack, its namespace and the version, or the release. A restore that stopped at the live blobs has `preBackupFound` too.

`opendustpan restore` prints these files. The backup before restore holds no copy of them. When state is among them, put the file back at its key from a copy of the blob store before you restore that backup. Without the file, that restore brings back a stack or a workspace with no state for that version. When you have no copy of the file, keep the restored data, or import the resources again.

The manifest must include a `registryFiles` object, even if it is empty. If the object is missing or `null`, the restore stops before staging any data. Run `opendustpan backup` again on the source installation, then restore the new backup.

A backup before restore that has a `damaged` list stays restorable, so that it can undo the restore. Only a backup that a restore of this installation started can have this list. `opendustpan backup check` and a restore refuse any other backup with a `damaged` list as corrupt. `opendustpan backup check` checks the objects that it holds. The backup holds no copy of the blobs of the `damaged` list. So a restore of it writes nothing to those keys and leaves them as they are. That restore succeeds with the warning `blobs-not-held`, and its answer has `notHeld` with the same values as `preBackupFound`. The audit log holds one entry with the counts and the first files. The restore leaves a registry file of the list out, so a release can name a file that the server does not hold. The answer names each release and version that has this file, up to 10, with the count of the others. It takes them from the release rows of the backup, and not from the manifest. When the manifest names another release, the answer says so. Publish a new version, or put the file back at its key from a copy of the blob store. `GET /api/dustpan/v1/backups/{id}` and `GET /api/dustpan/v1/backups/{id}/check` have `notHeld` too. For a backup of another schema version, the files have no names (`namesUnread`). `complete` is false in the answer of the check when `notHeld` is there. `opendustpan backup check` then prints the files and exits with status 1. The objects of such a backup are good, so a restore of it still runs. A restore refuses a manifest whose `damaged` list names a registry file with no release.

The restore does not rely on the conditional writes of the blob store. It reads the key again just before it writes. It also reads the staged copy of the blob and checks it against the manifest before it writes the live key. A staged copy that differs stops the restore, and the live key stays absent. Before each write of a blob, the restore checks that its worker still holds the claim on the restore.

A blob store that ignores conditional writes can still take a write of another writer between the last read and the write of the restore. Maintenance mode stops every other writer while the restore copies blobs. This is the protection against that gap.

During a rolling deploy, a worker that runs a binary below the minimum binary
version of the schema cannot claim a restore operation and never runs its
steps. The operation stays pending until a worker on a new binary takes it.

Before the server applies anything, it checks the manifest, the
key-encryption key, every named blob, and the SQL part, then loads the SQL
data into a staging area and checks the staged data. A failed check stops
the restore and leaves the live data as it was. A check-only request runs
the same checks and applies nothing:

```sh
opendustpan restore --server https://dustpan.example --backup bkp-aaa --check-only
```

A check-only restore prints that it changed nothing:

```text
restore rst-kxhi2mzykvpfartzahi4 succeeded (SQL 163840 bytes)
check only: no data changed
```

Before the apply, the server takes a backup of the live data and names it in
the restore result. To undo the restore, restore that backup. The restore
list names it:

```sh
opendustpan restore --server https://dustpan.example --backup bkp-bbb
```

While the restore applies, the server holds maintenance mode. The tool APIs
answer 503. A write to the installation API also answers 503 with
`Retry-After`: the restore replaces tokens, service tokens, principals,
grants, groups, roles, namespaces and policies, and a write in this time
would be lost. Reads of the installation API, the maintenance routes and the
backup and restore routes stay available. The server leaves maintenance mode
after the checks of the restored data passed, and after a failure or a cancel
before the swap. If an earlier restore left the live data unchecked, a failure
or a cancel before the next swap keeps the installation in maintenance mode.
Maintenance mode also stays on if an operator entered it before the restore,
or when an operator enters it during the restore and gets the answer 200: the
restore keeps that mode on, so leave it yourself after the restore. If the
restore fails after the swap and the restored data did not pass
its checks, the installation stays in maintenance mode: see
[A restore that failed after the swap](#a-restore-that-failed-after-the-swap).
The server does not enter
maintenance mode while an update, a run or a job that changes resources is
active, unless the request sets `--force`. With `--force`, the server cancels
the updates and the runs first and names them. It does not stop the jobs. See
[Jobs and maintenance mode](#jobs-and-maintenance-mode). If work starts during a
forced enter, the server tries again and cancels that work too, up to three
attempts. If work keeps starting, the server answers 409 and stays in normal
mode. The answer names the work that blocked the enter and, in `canceled`, the
work that the attempts canceled. Run the command again to cancel the work
that started last.

Do not leave maintenance mode while a restore runs. The server takes writes
again after the leave, and the backup that the restore takes before the swap
does not hold them. The restore then does not replace the live data, also when
somebody entered maintenance mode again. It ends `failed` with this error:

```text
maintenance mode ended during the restore, so the live data can hold newer writes; the live data did not change; start the restore again
```

A maintenance mode that somebody entered after the leave stays on.

Each write checks the stored installation state in its own database
transaction. After one server enters maintenance mode, every other server
refuses writes in its next request. A write that is already in progress
ends before the enter returns. A server that cannot read the installation
state refuses the write.

The enter waits for the writes in progress to end: up to 30 seconds on SQLite
and up to 10 seconds on PostgreSQL. If they do not end in that time, the enter answers 503 with
`Retry-After: 30` and the message `cannot enter maintenance mode: the writes
in flight did not end in time: try again later`, and the installation stays
in normal mode. Run the command again. An enter that finds maintenance mode on
waits in the same way, for example while a restore replaces the live data.

The audit log keeps its entries in maintenance mode: an entry that records a
refusal, a sign-in or a restore is never dropped. A console session that
exists stays valid until a restore swaps in the backup, but its last-use time
does not change. A new sign-in is not possible until the server leaves
maintenance mode. A server that starts in maintenance mode after a restore has
no session key until the mode ends: see
[Session keys](session-keys.md#after-a-restore).

### A restore that failed after the swap

After the swap, the restored data is live. The server then checks it. When a
check fails, the restore ends `failed` with the code `restore.data-unchecked`,
also when another server took the restore over. The installation stays in
maintenance mode, because the live data did not pass its checks. The restore
keeps the state `failed` and its warning.
`GET /api/dustpan/v1/maintenance` names the restore while the mode is on:

```json
{
  "state": "maintenance",
  "uncheckedRestore": {
    "id": "rst-kxhi2mzykvpfartzahi4",
    "failureCode": "restore.data-unchecked",
    "message": "the restored data is live and did not pass its checks, so the installation stays in maintenance mode: restore another backup whose data passes its checks, or explicitly leave maintenance mode with the restore ID and acknowledge the risk"
  }
}
```

Read `uncheckedRestore.id` for the restore ID and `uncheckedRestore.failureCode`
for the reason the installation stays in maintenance mode. Read
`GET /api/dustpan/v1/restores/{id}` for the error text of the failed check.
Use one of these ways out, in this order:

1. **Prefer another verified restore.** Restore another backup, for example the
   backup that the server took before the restore. When the data of that
   restore passes its checks, the server leaves maintenance mode and clears
   the mark of the unchecked data. If an operator entered the mode before the
   failed restore, the mode stays: end it with a leave that names no restore.
2. **Override the hold only when you accept its risk.** The explicit leave with
   the restore ID is an override. Send `uncheckedRestore` with the exact ID of
   the failed restore. This acknowledges the risk. It does not check the data,
   and it does not change the failed state or its warning. Only a caller with
   the action `server:maintenance` can do it.

   ```sh
   curl -X POST -H "Authorization: Bearer $DUSTPAN_ADMIN_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"uncheckedRestore":"rst-kxhi2mzykvpfartzahi4"}' \
     https://dustpan.example/api/dustpan/v1/maintenance/leave
   ```

   The server writes an audit entry in the same transaction. It names the
   person who left the mode, the restore, the code and the acknowledged risk.

The server checks the exact restore ID in the transaction that leaves the mode.
An empty body or `{}` names no restore. To name one, copy the ID from
`uncheckedRestore.id`. A server that receives a restore ID needs a backup
target, even in normal operation.

| Request and installation state | Answer from the server |
| --- | --- |
| The body has an invalid restore ID, for example an empty string. | 400 `request.body-invalid`. Check the ID and the JSON. |
| The request names a restore but the server has no backup target. | 503. Restart the server with `--backup-target`, then send the request again. |
| The installation is already in normal operation and the request is valid. | 200. Nothing changes. |
| The server still checks the live data, even if the request names the running restore. | 409 `maintenance.restore-unchecked`. Wait for the restore to end. |
| A failed restore keeps the mode and the request omits its ID or names another restore. | 409 `maintenance.restore-unchecked`. The answer gives the ID of the restore that keeps the mode. |
| A failed restore keeps the mode and the request names its exact ID. | 200. The override acknowledges the risk, writes its audit entry, and leaves the mode. |
| The installation is in maintenance mode but no unchecked restore keeps it, and the request names a restore. | 409 `maintenance.no-unchecked-restore`. Read the maintenance state again. |

Each of these 409 answers leaves the mode unchanged and writes a denied audit
entry. While the checks run, `GET /api/dustpan/v1/maintenance` names no restore.
A server with no backup target also names no restore. The health probes answer
only their status and disclose no restore details.

A change of the audit chain does not end this maintenance mode either.

If the ID of the restore in the `restores` table is damaged, the server cannot
read the maintenance state, leave the mode or start the swap of another restore.
Only a write to the database from outside the server can cause this. No API call
helps: fix the ID in the table.

The restore can replace the access tables, so your own access token can stop
working. The bootstrap administrator token is a setting of the server and still
works. If the restored access tables hold no administrator that you can use, make
a temporary administrator on the host with `opendustpan host create-temp-admin`.
See [Host recovery](host-recovery.md). The command works in maintenance mode.
With SQLite, stop the server first and start it again after the command. Then
use the token of that person for one of the 2 ways out. The audit entry of the
leave names that person.

The restore gives every namespace the same new failover version. It adds
one to the highest of the live versions, the versions in the backup and
the number that the last restore stored. A new namespace starts at this
number. For example, if the first restore has no namespace in the live
database or the backup, the next namespace starts at version 1. If you
restore that empty backup again, the server deletes the namespace and
stores version 2. A new namespace with the same name starts at version 2,
so the server refuses a write that still holds version 1.

The restore refuses a backup with a version above both 2^40 and the highest
version of the installation. The error names the version. Leases, update
tokens, locks and upload capabilities from before the restore stop
working, so no client can write data from before the restore into the
restored data. The restore also releases every OpenTofu workspace lock that
the backup holds, except a lock that an earlier restore set. A client that holds
a lock from before the restore must take a new lock and read the restored state
before it writes.

The restore ends each open job of the backup that can change resources or the
code in git: an apply, a destroy and a write-back. The backup cannot show if a
person canceled such a job later, so the server never starts it again. Start a
new job to make a new plan. A plan, a refresh and a drift check stay open. A
write-back that made its commit and waits for its state version stays open too.

The state and the reason of an ended job describe the job when the backup was
made, and also a change that ran when the restore replaced the data. A job that
waited in the backup can have run and ended after the backup, and the restored data
does not show it. The field `restored` of each job that had not ended in the backup names
the restore, its time and the state of the job in the backup.

- A job with the state `canceled` had changed nothing when the backup was made,
  and changed nothing when the restore replaced the data.
- A job that was running in the backup has the state `failed`. If its change had
  not started, it had changed nothing when the backup was made.
- A job whose change had started has the state `failed`, and its reason says that the
  result is not known. This is true for a change that started before the backup, and
  for a change that ran on the live server when the restore replaced the data. The
  restored state does not hold what that job did. When the job worked on an
  OpenTofu workspace, the restore locks the workspace. The reason of the lock names
  the restore and the job, and says if the change started on the live server.
- A write-back whose commit had started on the live server has the state `failed`.
  Its reason names the branch, or the field `restored.live` does. Search the branch
  for the trailer in the reason. The server does not clean up after this commit, and
  a review request can be open. The restore sets no lock for a write-back.
- A job whose live record the server could not read has the state `failed`, because
  nobody knows if a change ran. The restore locks its OpenTofu workspace too.

The field `restored.live` gives the state of the job when the restore replaced the
data, and the step that had begun. The state `unknown` says that the server could not
read the record. The field is not there for a plan, a refresh or a drift check: such
a job stays open. The field is later than the list of the work that the server names
when maintenance mode starts. A job can end between the two. When they differ, the
field counts.

A workspace whose job exists only in the live data, and not in the backup, gets no
lock, so a workspace with no lock does not prove that nothing ran.

After each restore, examine each stack and workspace whose job ran after the
backup. For a write-back, examine the branch in git too: a direct push stays, and
a review request that the job opened after the backup can still be open.

A write-back whose commit had started when the backup was made, with a review
request as its delivery, gets the usual cleanup after the restore. The server
closes the review request and deletes the branch. For each other write-back, the
paragraph before this one applies. The cleanup changes nothing when a person
merged the review request. When a person pushed to the branch, the server closes
the review request and keeps the branch, and the person can open the review
request again. The field `cleanup` of the job shows the result.

To continue on a workspace that a restore locked, compare its resources with its
state. Then run `tofu force-unlock` with the lock ID that the refused command
prints. This needs the action `unit:write-forced`. If the client encrypted the state, the
workspace must also permit forced writes (`allowForcedWrites`). No other unlock ends the
lock, and a later restore keeps it. The same rules apply when you restore the
backup into another installation.

The answer of `GET /api/dustpan/v1/restores/{id}` gives the counts in `jobs`,
and the command prints them. A check-only restore gives no such counts and names no
locks, because the swap makes them. The audit log has one entry for each job, and
one with the counts. A runner that still works on such a job gets a refusal. The
audit log keeps the exit code or the outcome that it reports. If the restore retired the runner, or does not
hold it, the refusal does not keep them.

A restore does not stop a pipeline outside the server that runs `pulumi up
--yes` or `tofu apply -auto-approve`, and such a pipeline can then change real
resources from the older state: stop these pipelines before you restore. After
the restore, look at a plan of each stack and workspace before you start them
again.

A forced restore can cut an apply that the backup does not hold. The job is then
gone after the restore, and its workspace has no lock. If an apply ran when you
started the restore, examine its workspace before the next apply.

The restore also expires the lease of every Pulumi update that was running when
the backup was made. The update stays `running` and its stack stays locked. The
client that holds the old lease token cannot renew the lease, save a
checkpoint or complete the update: each call answers 401 with the error code
`update.lease-expired`. The next update of the stack answers a conflict until
the old update ends. To unlock the stack, run `pulumi cancel` on it. The
cancel ends the update as canceled and builds its checkpoint from the journal,
as for any update whose lease ran out. When the restore expired at least one
lease, the audit log holds one entry of the restore that gives the count of the
expired leases.

### Jobs and maintenance mode

In maintenance mode, a runner cannot renew the claim of its job and cannot send
a result. When the claim ends, the launcher stops the tool of the job at once.
An apply that stops in this way can leave resources that are not in the state,
and the job loses its result.

So an enter without force, and a restore without `--force`, stop while a job
changes resources. The answer is 409 with the error code
`maintenance.active-work`. A restore ends as failed with the same text. The text
names each job with its unit and its phase:

```text
cannot enter maintenance mode while work is active: job job-abc of opentofu:acme/network (phase apply); wait until each job ends, or cancel it and wait for its end. With force, the server goes on while the jobs run, and a job can then lose its result and its state
```

These jobs count:

- A job that a runner or the server has claimed, in a phase that changes
  resources, the state or the code in git: `apply` or `deliver`.
- Such a job while its cancel runs, and after its runner stopped. It counts until
  the server stores the end of the job.
- A running job whose record the server cannot read. The answer has only its ID. Such a job stays until a person cancels it. See [Damaged jobs](jobs.md#damaged-jobs).

A plan and a job that no runner has claimed do not count. They change nothing, and
no runner gets a job in maintenance mode.

To enter maintenance mode with no risk for a job:

1. Stop new changes. Create a [change freeze](freeze.md) on each namespace that
   has jobs. A phase that runs already goes on to its end. As an alternative,
   [drain each runner](runner-pools.md#drain-a-runner). A drain does not stop
   the `deliver` phases, which run in the server. There is no one switch for all
   namespaces.
2. Wait until the running jobs end. Or [cancel](jobs.md#cancel-a-job) a job, and
   wait until the job has ended.
3. Enter maintenance mode, or start the restore, without force. If the answer
   still names a job, do step 2 again.
4. After you leave maintenance mode, end each freeze or each drain.

Use `force` only when a job hangs and nobody can cancel it. The server then goes
on while the job runs. The answer names each such job in `jobsLeft`, and the audit
log has an entry in `@server` that names them. Examine the infrastructure and the
state of each named unit before you start a new job on it. When the server
cannot read the jobs, `jobsLeft` says that the jobs are unknown.

The server refuses only when it starts maintenance mode. While maintenance mode
is on already, a second enter answers 200 and names the running jobs in
`jobsLeft`. A restore goes on too, names the jobs in the audit log, and replaces
the data of a job that still runs. So examine `jobsLeft` before you start a
restore. If it names a job, leave maintenance mode, wait until the job ends, and
enter it again without `force`.

An enter that fails after it started maintenance mode moves back to normal mode. If another enter found the mode on in between, also on another server, maintenance mode stays on for that caller. The error of the failed enter then says that the mode stays on. Leave the mode, wait until the named work ends, and enter it again. A forced enter does not try again in this case. If the database does not answer
at that moment, maintenance mode can stay on after the error. Read
`GET /api/dustpan/v1/maintenance` before you try again.

### Limits of a restore

The server checks the key that it started with before it writes anything. The
`opendustpan restore` command does not read `DUSTPAN_KEY_ENCRYPTION_KEY`. When
the server has no key, or its key does not open the backup, the restore stops,
names the key settings of the server, and leaves the live data unchanged. The
key must be the key of each record in the backup that a key-encryption key
wraps. When a record needs another key, the error names the ID of that key. A
restore that an earlier version of the server staged stops before maintenance
mode, because that version did not check each record. Run the restore again. To
restore a backup on a new server, start that server with the key of the server
that made the backup (`DUSTPAN_KEY_ENCRYPTION_KEY` or
`DUSTPAN_KEY_ENCRYPTION_KEY_FILE`), then run the restore.

The command refuses a backup of another schema version. The error names both
versions. Restore into the same schema version only. To change version, upgrade
the server instead.

The command also refuses a backup with a schema version below 168, the
baseline schema version. The baseline migration replaced every migration
before it, so no binary can restore such a backup. The error names the
baseline.

Before the server changes anything, it checks the manifest, the
key-encryption key, each table file against its descriptor, and each blob
against its size and MD5. It loads the table files into a staging area. The
stage checks the staged data against the row counts, the blob references and
the foreign keys of the manifest. A failed check leaves the live data unchanged.

The stage also checks each saved view with the rules of a new view, and with
the limits of a create: 100 saved views for one owner in one namespace, and
10000 saved views in one namespace. A backup over a limit is corrupt. The
restore stops and leaves the live data unchanged. The error names the owner or
the namespace, the number of saved views and the limit, for example `namespace
"acme" has 10001 saved views, the limit is 10000`.

The stage also checks the hash chain of the audit log, scope by scope. Each
hash must match the fields of its entry and the hash of the entry before it,
and no sequence may be missing. A backup with a changed, deleted or added
audit entry is corrupt. The restore stops and leaves the live data unchanged.
The error names the scope and the first sequence that does not match, for
example `staged audit chain of scope "acme" fails at sequence 2`. A scope
without a hash chain passes only when its first entry comes after the audit
entry that turned the chain off. The check cannot see entries deleted from the
end of a scope. The hash takes no key, so a person who can write the backup can
also compute the hashes again: the check finds a change that did not update
the hashes, not every change. A signed checkpoint of the audit log shows such
changes.

The command refuses a backup with no manifest or with an unknown format
number. The refusal does not change the live data.

Disaster recovery on a new machine: start the server on an empty database
with the same key-encryption key, then restore through the API. The
bootstrap admin token can restore into the empty installation. The new
database may be the other kind. The new installation has no record of the
backup, so check it with `opendustpan restore --backup <id> --check-only`, not
with `backup check`.

Stop every old server and every old runner before you restore into an empty
database. The new database does not know the failover versions that the old
installation used after the backup, so it can accept a write of an old server.
When you cannot stop an old server, give the new database another address or
other credentials, so that the old server cannot connect to it.

A restore replaces the access tables only when the caller holds server:restore-access, which only the site administrator holds. Any other restore keeps the current principals, temporary administrators, roles, grants, tokens, preferences of people and sign-in providers. It also keeps the [agent HMAC key](agent-connection.md#the-agent-hmac-key), the registration of the GitHub App and the map of GitHub installations to namespaces. A revoked token stays revoked, and a disabled sign-in provider stays disabled. The sign-in providers include their client secrets and the issuer of each provider ID. The keys of the model connection and the notification sinks come from the backup, and so do the installation keys that seal their values.

A restore that keeps the current access tables compares each namespace that they name with the backup. It checks current grants, principals (also deleted ones), trust rules, trust bundles and GitHub installations. If the backup does not hold the namespace, or holds it with another ID, the restore stops before it changes anything. The check-only run gives the same refusal. It names each namespace with its live ID and its ID in the backup, also a namespace on which the reader has no grant. So server:restore can show the names of all namespaces.

To continue, ask a site administrator, who holds server:restore-access, to restore the same backup. That restore replaces the access tables too.

While a restore checks or applies, `opendustpan host create-temp-admin` refuses and writes nothing. A restore that replaces the access tables also replaces a temporary administrator that the command made before the restore. See [Host recovery](host-recovery.md). When no administrator can sign in after a restore, use [Nobody can sign in](nobody-can-sign-in.md).

A restore needs the key-encryption key that encrypted every key in the backup, also when it keeps the access tables. The check opens a key of the backup with it: a key of a namespace, or else a key of the sign-in providers. A restore with another key stops before it changes anything.

### When a key-encryption key is lost

A key-encryption key wraps data keys and item keys. An item key opens the
events of one Pulumi update, one stored plan or one job log. Each record names
its key-encryption key by an ID, for example `builtin-0123456789abcdef`. The ID
holds no key material.

A server holds one key-encryption key. The restore refuses a backup when one
record needs another key. It refuses also when only item keys need the other
key. The live data stays unchanged.

To find the IDs of the keys that a backup needs and the server does not hold:

1. Run the restore with `--check-only`. It changes nothing.
2. Read the error. It names each ID, at most 20 of them, and the count of the
   rest.

An earlier version of the server with a PostgreSQL database could leave the IDs
of item keys out of the manifest. The restore reads the records, so its error is
complete.

There is no way yet to restore a backup without the key of each record. This
is also true for a backup with records of two keys, even when you have both
keys. You can do this today:

- Find the key. Look in the secret store and in the settings of each server
  that wrote to this database. Start a server with that key on an empty
  database, and run the restore with `--check-only` there.
- Restore an older backup that needs only the key that you have.
- Keep the backup, its blobs and each key that you have. Without the lost key,
  nobody can open the records that it wraps.

### Data that a restore makes again

Each kind of restore makes the state version of each stack and workspace again
from the restored data. An apply of a saved plan stops when the plan read
another state version than the restored one. An apply claim on another state
version than the restored one is not accepted.

A plan that read exactly the restored version still passes. Such a plan can
describe resources that exist already, because an apply after the backup made
them. So make a new plan after a restore.

Some development builds before the first release did not do this on PostgreSQL
in a restore that kept the access tables. They also did not apply the
revocations of the maintenance mode again to the runners and the join tokens,
and they did not keep the state of the audit chain. A start of a newer server
does not add the missing data. If you ran such a restore:

1. Retire each runner and revoke each join token again that you ended in
   maintenance mode during that restore. See
   [Find the entries that a restore replaced](#find-the-entries-that-a-restore-replaced).
2. Upgrade the server.
3. Enter maintenance mode. The server refuses while
   [a job changes resources](#jobs-and-maintenance-mode). A write between the backup and the restore of the
   next step is lost, and maintenance mode refuses such a write.
4. Make a new backup and restore it. The restore makes the missing data again,
   and you keep the writes from before this backup.
5. Leave maintenance mode.
6. Make a new plan for each plan from before this restore.
7. Run `opendustpan audit-chain status --server https://dustpan.example`. If
   the state is not the one that you set, set it again. See
   [Turn the chain on or off](audit-log.md#turn-the-chain-on-or-off).

### Find the entries that a restore replaced

Each kind of restore replaces the audit log with the log of the backup. The
entries between the backup and the restore are in two other places:

- An audit sink holds each entry that the server sent to it. See
  [Send a copy to a sink](audit-log.md#send-a-copy-to-a-sink).
- The backup that the server made before the swap holds the entries up to that
  backup. The field `preBackupID` of `GET /api/dustpan/v1/restores/{id}` names
  it. An entry that came after this backup and before the swap is only in the
  sink.

The table files of the backup are plain JSON Lines. In the backup target, this
command shows the entries of retired runners and of revoked join tokens. The
field `changes` of each entry holds the ID of the runner or of the join token:

```sh
zcat backups/<preBackupID>/*/sql/audit_entries.jsonl.gz | grep -E 'runner-retired|join-token-revoked'
```

### Console sessions after a restore

A restore ends every console session, also the session of the person who
started it. It also deletes every sign-in that started and did not finish.
Both occur in the transaction that swaps in the backup, also when the restore
keeps the access tables. The restore writes one entry in `@server` with the
action `restore:end-sessions`. The entry names the restore, the count of the
ended sessions and the count of the deleted sign-ins.

After the restore, each person signs in again. That is possible when the
server leaves maintenance mode:

- When the restore entered maintenance mode, the server leaves the mode when
  the restore ends. There is one exception: after a failure between the swap and
  the end of the checks, the mode stays until a person acts. See
  [A restore that failed after the swap](#a-restore-that-failed-after-the-swap).
- When an operator entered the mode before the restore, the mode stays, and no
  person can sign in to leave it. Leave the mode with an access token that has
  the action `server:maintenance`, for example a bootstrap admin token:

  ```sh
  printf 'Authorization: Bearer %s\n' "$DUSTPAN_ADMIN_TOKEN" | curl -X POST -H @- \
    https://dustpan.example/api/dustpan/v1/maintenance/leave
  ```

  The server does not start without a bootstrap admin token, so each
  installation has one. If you cannot get it, make a temporary administrator
  on the host (see [Host recovery](host-recovery.md)).

Before you enter the mode, make sure that you have one of these tokens.

### Fix live files with wrong bytes

First look at the reasons in `preBackupFound`. The reason `unopened` can also come from a wrong key. A server whose key-encryption key does not open the stored keys does not start. If every state file of a namespace is in the list, do not move the files: check the keys first.

The backup that you restore holds a copy of a file only when the file is not newer than that backup. In `preBackupFound`, `restoredBackup` is `held` or `not-held` for each file. `opendustpan restore` prints it too. The value `held` says only that the backup lists the key, and not that its copy has good bytes.

1. Keep the wrong file under another name first. When the value is `held`, copy the file from `blobs/<key>` in the backup target over the live file at `<key>`. The copy has the same bytes as the good live file. For a registry file, these are the plain bytes. Files of the other kinds can be sealed. This works for state and for every other kind of file, and no bound applies.
2. When the value is `not-held`, take the good bytes from another copy of the blob store. A snapshot of the volume or of the bucket is such a copy. When you have no such copy, move the wrong file away from the blob store and keep it. The restore does not bring this file back.

You can also move a file with the value `held` away. The restore then writes it back. But the restore stops when more files are missing than the bound allows. In a small installation, 2 files can be more than the bound. Keep each moved file until you see that its data is back.

### Check for units with a change hold

After the server swaps in the restored data, `opendustpan restore` lists the IDs
of units with an open change hold. Check this list even if a later cleanup step
failed. The swap has already taken effect.

`GET /api/dustpan/v1/restores/{id}` returns the first 500 IDs in `heldUnits`,
in ID order. If there are more, the answer includes `moreHeldUnits` set to
`true` and the command says it omitted some units. An unlisted unit can still
have a hold. The answer omits both fields when there are no holds.

### Check the runners after a restore

A restore takes the runners and the join tokens from the backup. This is true for both kinds of restore. The server compares them with the data before the restore, by ID, and gives no access back:

- A runner that somebody retired after the backup stays retired.
- A join token that somebody revoked or used after the backup stays revoked or used.
- A runner that got another key after the backup keeps the key that it had before the restore. The key in the backup does not work again.
- A runner that somebody drained after the backup stays drained, so it gets no new job. End the drain when you want jobs on it again.
- A runner or a join token that the data before the restore does not hold comes back retired or revoked. For example, somebody deleted its pool after the backup.

The answer of `GET /api/dustpan/v1/restores/{id}` has the counts in `runners`, and `opendustpan restore` prints them. The audit log has one entry in `@server` for each runner and each token. The actions are `restore:keep-runner-retired`, `restore:keep-runner-key`, `restore:keep-runner-draining` and `restore:keep-join-token-ended`. Each entry names the ID, the pool and the reason.

A runner that joined after the backup is not in the data after the restore. When you undo the restore, this runner comes back retired. Issue a new join token and join it again. The same is true for each runner of a deleted pool.

**A restore into an empty installation is the exception.** The server is empty when it holds no namespace and no earlier restore replaced its data. It cannot know what ended after the backup, so each runner and each open join token of the backup is active again. The restore then has the warning `restored-runners-active`, and `activeRunners` and `openJoinTokens` give the counts. The audit log has one entry `restore:keep-runners-active`. Do these steps:

1. Enter maintenance mode before you start the restore. A runner gets no job while it is on, and the restore does not end it. The server refuses while [a job changes resources](#jobs-and-maintenance-mode).
2. Find what ended after the backup. Read the audit log of the old server, or the copy at your audit sink. Look for the entries of `namespace:manage-runners` after the start of the backup. When you have neither, treat each runner as ended.
3. List the runners and the join tokens of each pool.
4. Retire each runner that ended after the backup. Drain again each runner that somebody drained after it. Retire also each runner that got another key after it, because its old key works again. Revoke each open join token.
5. Leave maintenance mode.
6. Issue new join tokens, and join the runners again that you still need.

The commands use the file `access.header` and the variable `api` of [Operate a runner in a jobs pool](runner-operator-guide.md). Set the variable `server` to the URL of the server. This is step 1:

```sh
curl -q -fsS -H @access.header -d '{}' "$server/api/dustpan/v1/maintenance/enter"
```

Let the running jobs end before you enter maintenance mode. In maintenance mode a runner cannot renew the lease of its job. Under many writes, the entry itself can delay a renewal too. The lease is 90 seconds, unless the pool sets another value. Shortly before it ends, the runner stops the tool at once. Changes that the tool did not save yet are then not in the state. When a runner polls again, a plan or a preview runs again. A job that was changing resources fails with a message like this one: `the executor stopped during step "<name>", which can change resources: read the state of the unit before you start a new job`. Compare the state with the real resources before you start it again.

These are steps 3 and 4, for the pool `ci` of one namespace:

```sh
curl -q -fsS -H @access.header "$api/runner-pools"
curl -q -fsS -H @access.header "$api/runner-pools/ci/runners"
curl -q -fsS -H @access.header "$api/runner-pools/ci/join-tokens"
curl -q -fsS -H @access.header -X POST "$api/runners/$runner/retire"
curl -q -fsS -H @access.header -X POST "$api/runner-pools/ci/join-tokens/$token_id/revoke"
```

This is step 5:

```sh
curl -q -fsS -H @access.header -X POST "$server/api/dustpan/v1/maintenance/leave"
```

Do the same steps after a restore when the data before it was not complete, for example an old copy of the disk.

### Check the keys of the OIDC issuer after a restore

A key of the [OIDC issuer](oidc-issuer.md#keys) can end after the backup, for example in an emergency rotation after a leak. So a restore does not make a key of the backup active when it was not active before the restore. This is true for both kinds of restore:

- A namespace that the installation held before the restore keeps its keys from before the restore, with their states. A deleted key stays deleted. The clouds do not have to read a new key set.
- A namespace that the installation did not hold before the restore has no key after it. It gets new keys at its first token. This is also so when the server cannot read the table of the keys from before the restore.

The answer of `GET /api/dustpan/v1/restores/{id}` has the counts in `issuerKeys`, and `opendustpan restore` prints them. The audit log has one entry or more in `@server` for each changed namespace, with the action `restore:keep-issuer-keys` or `restore:end-issuer-keys`. The entry names the ID and the new state of each changed key.

When a namespace has no key that signs, the restore has the warning `issuer-keys-new`. Do these steps for each of these namespaces:

1. Make the new keys with `POST /api/dustpan/v1/namespaces/{namespace}/issuer/keys`.
2. When you host the issuer files yourself, copy them again. See [Host the issuer files yourself](oidc-issuer.md#host-the-issuer-files-yourself).
3. Make sure that each cloud reads the new key set. Add the new key by hand to each relying party that needs a fixed key.

This also occurs when you restore the backup of another installation and then go back to your own backup. The installation did not hold your namespaces between the two restores, so it cannot know which keys ended.

**A restore into an empty installation is the exception.** The server is empty when it holds no namespace and no earlier restore replaced its data. It cannot know which key ended after the backup, so the keys of the backup sign again. The restore then has the warning `restored-issuer-keys-active`, and `activeKeys` gives the count. The audit log has the entry `restore:keep-issuer-keys-active` for each namespace, with the IDs of the keys. When a key of a namespace ended after the backup, or when you do not know it, make an [emergency rotation](oidc-issuer.md#emergency-rotation) in that namespace. The server refuses a rotation in maintenance mode, so make it immediately after the server leaves the mode. A job can get a token that an old key signs in that time. To prevent this, stop your runners before the restore and start them after the rotation.

### Check the triggers and the sharing rules after a restore

A restore takes the triggers and the output sharing rules from the backup. The answer of the restore does not list them.

- A sharing rule that somebody deleted after the backup shares the outputs again.
- A trigger that somebody disabled or deleted after the backup is back and enabled. It starts nothing by itself, because in this version a trigger starts a plan only when a person fires it. A person can fire it again.

The routes of the triggers and the sharing rules answer 503 in maintenance mode, so you cannot do this check before the server leaves it. A job can read the outputs through a deleted rule in that time. To prevent that, stop your runners before the restore. Do these steps:

1. Before the restore, save the lists of the triggers of each unit and of the output sharing rules of each namespace.
2. After the server leaves maintenance mode, read the lists again. Compare them with the saved lists.
3. Delete each sharing rule, and disable or delete each trigger, that ended after the backup.
4. Start your runners.

The [triggers API](../reference/triggers-api.md) gives the routes of the triggers.

### Notifications that waited in the backup

A backup can hold notifications that the server had not sent at that time. The server usually sent them after the backup, so a restore ends them. This is true for both kinds of restore. The server does not send them by itself after the restore.

A person can send a skipped delivery again, see [Send a delivery again](notification-destinations.md#send-a-delivery-again). The history of the subscription shows the newest 1000 deliveries. A notification with no delivery cannot be sent again.

The answer of `GET /api/dustpan/v1/restores/{id}` has the counts in `notifications`, and `opendustpan restore` prints them:

- `waitingDeliveries` counts the deliveries that waited for an attempt. Their state is now `skipped`.
- `unroutedNotifications` counts the notifications that had no delivery yet. They get none. The count includes notifications that match no subscription, so it can be higher than the number that receivers miss.

The audit log has one entry in `@server` with the two counts. The server sends each notification that it makes after the restore.

### Check the retracted profile revisions after a restore

A restore takes the profiles and their revisions from the backup. This is true for both kinds of restore. A profile revision that somebody retracted after the backup stays retracted. The server brings the retraction over from the data before the restore, with the reason, the person and the time.

The replacement of a retraction can change. When the backup does not hold the old replacement, or it is retracted, the replacement is the newest earlier revision that is not retracted. When there is none, it is the newest revision that is not retracted. When each revision of the profile is retracted, the retraction has no replacement.

The restore moves no tag, because a move can change where secrets go. The server refuses each tag that names a retracted revision until a person moves it.

After an earlier restore, a document can have another number in the backup. The server compares the documents of the profile too, so it retracts the revision with the retracted document under its number in the backup. Then `revisionBefore` in the answer has the number from before the restore. A revision with the same number and the same document on both sides stays open when it was open before the restore. This is so also when another revision with that document is retracted.

The number of a retracted revision can name another document in the backup. Then the server does not retract that document. The answer of the restore names the revision. Read the revision, and retract it when it must not open.

The answer of `GET /api/dustpan/v1/restores/{id}` has these fields in `retractions`, and `opendustpan restore` prints them:

- `kept` counts the revisions that stay retracted. `changedReplacements` counts the ones of them with another replacement or with none.
- `refusedTags` counts the tags that the server refuses now.
- `otherDocuments` counts the revisions that are not retracted now, because the document differs.
- `revisions` names the first 100 revisions, with the replacement before and after the restore and with the refused tags. The revisions that are not retracted come first.

The audit log has one entry in `@server` for each revision. The actions are `restore:keep-revision-retracted` and `restore:leave-revision-open`. Do these steps for each revision that stays retracted:

1. When `newest` is true, each open of the profile fails. Roll back to the replacement. When there is no replacement, save a new revision.
2. Move each refused tag to a revision that is not retracted.

This is step 2, for the tag `stable` and the revision 4. Set the variable `profile_id` to the value of `profile` in the answer. The file `access.header` and the variable `server` are the ones of [Check the runners after a restore](#check-the-runners-after-a-restore):

```sh
curl -q -fsS -H @access.header -X PUT -d '{"revision": 4}' "$server/api/dustpan/v1/namespaces/acme/profiles/$profile_id/tags/stable"
```

### What else comes back after a restore

A restore also takes these records from the backup. When somebody deleted or changed one after the backup, the older record works again. The answer of the restore does not list them.

The server uses these records without an action of a person:

- **Notification sinks and subscriptions.** The server sends new notifications to the address and with the secret of the backup.
- **Settings of a namespace.** Check these after a restore: the switches for forced and unlocked writes, the output sharing default and the source filter.

These records work again when a person or a job uses them:

- **The registry.** A release that you revoked is published again, and a key that you deleted is trusted again.
- **Connections to a Git host.** A job can read the repositories of a deleted connection again.
- **Profiles.** A profile that somebody deleted after the backup is back. When the server had already deleted its data for good, a revision that was retracted after the backup can be used again. This also happens after two restores, when the first backup does not hold the retracted revision and the second one holds it open. Each restore reads only the data directly before it.
- **The proxy credential of a runner pool and the AI connection.** The old secret is back, and the new one is gone.

Make a list of the changes after the backup before you start the restore, and make each change again after it. When a secret leaked, revoke it also at the service that accepts it. A restore cannot bring it back there.

### Purged and redacted content after a restore

A backup from before a purge or a redaction still holds the content. The server keeps a record of each purge and each redaction. A restore keeps these records and applies them to the restored data before it ends the swap:

- A stack or a workspace that was purged after the backup is purged again. The state, the history and the secrets are gone. The retention expiry deletes its blobs again, 24 hours or more after the restore.
- A stack or a workspace that was made and purged after the backup stays gone. The retention expiry still deletes its blobs.
- A file set, plan or log version that was redacted after the backup is redacted again. Nobody can read it.
- When a clean copy replaced a log after the backup, the backup holds only the old version. After the restore the whole log of that step is unreadable.

The audit log has one entry in `@server` for each of them. The actions are `restore:purge-again` and `restore:redact-again`. The answer of `GET /api/dustpan/v1/restores/{id}` has the counts in `shreds`, and `opendustpan restore` prints them.

The restore can copy the blobs of this content back into the live blob store. So after a restore the target `@live` of each record is `pending` again, also when it was `done` before.

A backup is a file from outside, so the server checks the records that it holds:

- A record that is not valid stops the restore before it changes the live data. This is also so for a record that names the content of another stack, workspace, plan or log. It is also so for a redaction of an item whose key still works in the backup. The error names the record.
- A record can name content that nobody purged or redacted here. For example, a backup of another installation can hold the purge of a stack that is live here. It can also hold the redaction of a log that you can read here. It can also name a namespace or a key that the restored data does not hold. The record stays, but the server deletes nothing for it. So you can go back to the backup from before the restore, and the content is readable again.

This protects only content that was live here immediately before the restore. The server compares a record with the data that it replaces, and not with older data. When the content was not live at that time, the server cannot tell whose record it is. Then it applies the record. This can occur in these cases:

- A new, empty server gets the backup of another installation first, and then its own backup.
- A server gets a backup without the content, then the backup of another installation, and then its own backup.

Then the last restore purges or redacts the content again. To get the content back, restore your own backup into a new, empty installation.

The answer counts these records in `stoppedRecords`. It also counts each record that had no effect in the backup already. The audit log has one entry for each, with the action `restore:stop-shred`. The entry names the record, and the unit, the plan or the log version that the record is about. A later restore that brings such content back writes the entry again. When nobody may have the content, purge it or redact it. The new record takes the place of the old one.

A backup from before this version of the server does not restore on this version. Make a new backup after the upgrade.

The restore cannot apply a record that it does not find:

- **A purge from before this version of the server** has no record. The restore brings the unit back. When the backup holds such a purge, the restore does not take over the delete of its blobs. The blobs that are still there can stay. Look for them in the blob store by the ID of the unit. Find these units in the audit log before you start the restore: look for the entries of `unit:purge` after the start of the backup. After the restore, delete and purge each of them again.
- **A restore into another installation** finds no record of a later purge or redaction. It keeps the records that the backup holds. Look in the audit log of the old server for the entries of `unit:purge` and `unit:redact` after the start of the backup, and make each change again.

The content stays in the backups themselves. No purge and no redaction changes a backup. Delete each backup from before the change when nobody may have the content.

### Cancel a restore

A restore can stop before it swaps the staged data into the live data. No CLI
command cancels a restore. Send the request to the installation API with a
token that has the action `server:restore`:

```sh
printf 'Authorization: Bearer %s\n' "$DUSTPAN_ADMIN_TOKEN" | curl -X POST -H @- \
  https://dustpan.example/api/dustpan/v1/restores/rst-aaa/cancel
```

| Answer | Meaning |
| --- | --- |
| 202 | The restore stops before the swap. Its row ends failed with the text `restore canceled before the swap`. A second cancel answers 202 again. The restore row can stay `checking` until the step that runs ends. The time depends on the step that runs. In one test run with about 1.2 GB of blobs, this took about 13 seconds. Read `GET /api/dustpan/v1/restores/{id}` until its status is `failed`. |
| 409 `restore.swapped` | The restore already swapped the data. It runs to its end. To undo it, restore the backup taken before it. |
| 409 `restore.ended` | The restore already ended. |
| 404 | No restore has this ID. |

Each cancel of a known restore writes an audit entry. A canceled restore
leaves the live data unchanged. The server leaves the maintenance mode that
it entered, unless an earlier restore left live data that did not pass its
checks, or a change of the audit chain waits. A maintenance mode that an operator
entered before the restore stays too. In all other cases the state of the
installation is `normal` when the restore is `failed`. The audit log of a restore that stopped before the swap holds an
entry with the outcome `failure` and the text `canceled before the swap` (or
`failed before the swap`, or `stopped before the swap` for a restore that
ended with no end write). The text says that the live state, history and
access tables did not change. The entry that the
server writes when it accepts the start says `requested`, with the outcome
`success`, because it records the accepted request only. A restore that fails
after the swap writes an entry with the outcome `failure` and the text
`failed after the swap`. When the server recovers a restore that stopped
without a final record, it adds one to each live failover version if the
restore could have changed the installation. This check also applies to a
cancel. A check of a backup alone does not change the versions.

### A backup that changes during a restore

A restore records the SHA-256 of the manifest when it stages the backup. Each
later step compares the manifest in the target with this value. The restore
also compares the size and the MD5 of each blob with the manifest before it
writes the blob into the blob store of the server.

When the manifest or a blob changes before the swap, the restore ends `failed`
and the live data stays as it was. After the swap, the server copies each blob
that the restored data names and that is missing in its blob store. When the
manifest or such a blob changed, the server writes no changed bytes, and the
restore ends `failed`. For example, the error text can start with this message.

```text
object "blobs/<key>" of the backup has other bytes than the manifest names: backup data is corrupt: the database is restored, and blobs that it names can be missing: make sure that nobody else can write to the backup target, then run opendustpan restore --backup bkp-<id> to restore the data from before this restore
```

The restored database is live. The installation stays in maintenance mode
because the restored data did not pass its checks. A stack or workspace with
a missing blob cannot be read. Keep maintenance mode on while you check the
backups. See [A restore that failed after the swap](#a-restore-that-failed-after-the-swap).

Never copy an object that a text or a check names as changed into the blob store
of the server. Do these steps in this order:

1. Find out who can write to the backup target, and take the write access away
   from everybody but the server. A backup has no signature. So a backup in a
   target that somebody else can write to is not safe to restore, also when the
   check of step 2 finds nothing: a person who changes a blob can change the
   manifest to match it.
2. Run `opendustpan backup check` for the backup that the text names, and for the
   backup that you restored. The backup in the text is the one that the server
   made before the restore. The backups in one target share the objects under
   `blobs/`, so a changed object can be a part of both. The check stops at the
   first bad object and names it. Put its good bytes back, for example from an
   earlier object version of the store, and run the check again until it finds
   nothing. When an object has no good bytes, a backup that names it cannot be
   restored. The other one of the two backups can still be good.
3. Run the restore command in the text, or restore another backup whose check
   finds nothing, from a target that nobody else could write to.

When more live blobs are missing than the bound allows, the restore of step 3
stops before its swap and says so, also with `--force`. The live data stays as it
was. The text names at most 10 keys. Then do these steps:

1. Find the full list. The answer of `GET /api/audit/entries?organization=@server`
   has an entry with the object
   `backup bkp-<id> before restore rst-<id> found <n> missing and <n> damaged live blobs`.
   It names the backup that the stopped restore made, and the worker log names it
   too. In the backup target, `backups/<id>/live.json` of this backup names the
   attempt. The list is `damaged` in `backups/<id>/<attempt>/manifest.json`. Each
   entry has the key, the state, and the size and the MD5 of the live record.
2. For each entry with the state `missing`, compare the size and the MD5 of the
   object `blobs/<key>` in the backup target with the entry. When both are equal,
   copy the object to `<key>` in the blob store of the server. When one differs,
   or when there is no such object, leave the key out. For an entry with
   `"sealed": true`, the values are those of the bytes before the server sealed
   them. Then compare the object with the entry of the same key in `blobs` of the
   manifest of the backup that you restored. The next restore opens the sealed
   bytes and refuses them when they are wrong.
3. Run the restore command again. It goes on when the missing blobs are within
   the bound. The keys that you left out stay in its warning. When it stops
   again, its backup before restore has a new list: do these steps again with it.

When a wrong copy is already at a live key, the restore stops with the text
`live blobs whose bytes do not match their records`. Put the good bytes at the
key. When there are no good bytes, delete the wrong copy: the key then counts as
missing, and you leave it out. A blob with no good bytes in any copy is lost. A
stack or a workspace of the live data that needs it cannot be read, so restore a
backup that does not name it.

Other texts can follow a swap. Each one of the first four says that the database
is restored:

- `live blob "<key>" has other bytes than backup bkp-<id>`: the backup is good,
  and the blob store of the server has other bytes at this key. The restore does
  not overwrite them. Run `opendustpan backup check` for this backup. When it
  finds nothing, copy the object `blobs/<key>` of the backup target to `<key>` in
  the blob store of the server. Then run the command in the text.
- `restore failed`: a check did not end after 5 tries, for example because the
  backup target did not answer. The server log has the cause. When it is gone,
  run the command in the text.
- `restore stopped with no end`: the workers stopped in each try after the swap,
  or the server could not store the end of the restore. The server log has the
  cause. When it is gone, run the command in the text.
- `restore canceled`: a cancel ended the restore after the swap. Run the command
  in the text.
- `the server could not read whether the database is restored`: the database
  gave an error at the swap, and the server could not read the result after it.
  The live data is the data of the backup or the data from before the restore.
  The command in the text is right in both cases: it restores the data from
  before the restore. The audit log then has an entry with the text
  `failed at the swap`.

### Staging areas and temporary blobs

A restore loads the backup into a staging area. On PostgreSQL the staging area
is a schema named `restore_stage_<id>_<n>`, and after the swap the old live
data stays in a schema named `restore_prev_<id>` until the restore drops it.
On SQLite the staging area is a file next to the database file, named
`<database>.stage-rst-<id>-<n>`. A blob that the restore copies goes first to
a temporary key under `restore-tmp/` in the live blob store.

On PostgreSQL each lock request to drop an old schema waits up to five
seconds. If a lock blocks the drop for longer, the worker releases its claim
and waits before it tries cleanup again. The restore stays in `applying`
after the swap. A lock timeout is not a failed try, and the worker does not
repeat the swap.

The cleanup waits 10 times at most. The `cleanup` object of
`GET /api/dustpan/v1/restores/{id}` shows the count in `deferrals`, the limit
in `limit` and the reason of the last wait in `lastWait`. The audit log gets
one entry at the first wait and one entry at the tenth. At the tenth wait the
restore ends `failed` with the error `restore cleanup stopped after 10 waits
for a lock on the old data`. The swap stays: the restored data is live. The
old data stays in the schema `restore_prev_<id>`, where `<id>` is the restore
ID without `rst-`. The error names the command that drops it. The schema uses
disk space, and it does not stop a later restore or an upgrade.

To find the session that holds the lock, run this query on the database as a
role that can read `pg_stat_activity`:

```sql
SELECT a.pid, a.usename, a.application_name, a.state, a.xact_start, a.query
FROM pg_locks l
JOIN pg_class c ON c.oid = l.relation
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_stat_activity a ON a.pid = l.pid
WHERE n.nspname LIKE 'restore\_prev\_%' AND l.granted;
```

End the transaction in that client, or end the session with
`SELECT pg_terminate_backend(<pid>);`. Before the tenth wait, the next try
of the cleanup then drops the old data. After the tenth wait, drop the schema
as its owner, or let the cleanup of the next restore drop it:

```sql
DROP SCHEMA "restore_prev_<id>" CASCADE;
```

This command deletes the data from before the restore. Make sure that you do not
need it, and that the restore ended.

On SQLite, the swap step first makes a copy of the staged database file, next
to the live database file, and swaps in the copy. When the swap step fails or
stops, a worker runs it again from the staged file, which did not change. Thus
the disk needs free space for two more files of the size of the restored
database: the staged file and its copy. The copy does not block a write. In one
run, the copy of a file of 491 MiB took 0.8 s to 1.4 s.

The last steps of a restore drop its staging areas and delete its temporary
keys. A restore that fails drops them too. A restore that stopped with no end
can leave them: the next restore drops them. A restore that you cancel counts
as a restore that stopped with no end. A cancel in the check step can leave the
PostgreSQL schemas `restore_stage_<id>_<n>` and `restore_stage_<id>_<n>_control`
until the next restore drops them. If you take your own dump of a
PostgreSQL database, leave out these schemas:

```sh
pg_dump --exclude-schema='restore_*' "$DATABASE_URL"
```

Before you put such a dump back, do the steps of
[Before you put a database back outside the backup feature](#before-you-put-a-database-back-outside-the-backup-feature).

The restore never deletes a live blob and never writes over one. When a live
blob is damaged, or has other bytes that differ from the backup, the restore
stops and writes nothing over it. See [Restore a backup](#restore-a-backup).

### Before you put a database back outside the backup feature

This applies to a dump, a volume snapshot, a point-in-time restore and a copied
database file. Do these steps in this order:

1. Let each `tofu` and `pulumi` command that runs against this installation end,
   or stop it. Look at your CI too. A command that still runs may write its old
   state into the database that is back.
2. Stop every runner. Check that no job that a runner started still runs.
3. Stop every server.
4. Put the database back. Then start the servers, and after them the runners, on
   that database only.

Do not start a second server on a copy with the same blob store. It can delete
state of the original. See
[Do not share a blob store between two databases](s3-blobs.md#do-not-share-a-blob-store-between-two-databases).

The failover versions go back too, so the database cannot tell an old server or
an old runner from a new one, and it can accept a write of an old server or an
old runner.

When you can, use `opendustpan backup` and `opendustpan restore` instead: the
end-to-end tests of the project cover that way.

### Blob keys that a restore refuses

A restore writes only blob keys of the form `namespaces/<namespace ID>/...`.
The manifest of a backup is not signed, so a person who can write to the
backup target could name another key. The restore refuses a manifest that names
a key under `audit-checkpoints/`, `store-checks/` or `restore-tmp/`, and any
other key outside `namespaces/<namespace ID>/`. It makes these checks before it
stages or writes anything. The restore ends failed with the text "backup names
a blob key that a restore does not write", and writes an audit entry that names
the key. To find the cause, compare the manifest of the backup with a copy that
you trust.

The backup itself makes the same check. When a row of the data names a blob
under such a prefix, the backup fails with a text that names the key and tells
you to delete the row that names it. No backup is written that a restore would
refuse. A restore also pins the whole manifest when it stages the backup, and it
refuses a manifest that changed in the target after that.

### Revocations in maintenance mode

A write that only reduces access runs in maintenance mode. You can end a
compromised session or revoke a compromised token at any time, also while a
restore applies. These writes run, each with its audit entry:

- a sign-out, which ends the session of the person.
- the end of a session by an administrator.
- the revocation of an access token or a service token.
- the revocation of a grant. A grant only allows, and a limit is a ceiling, so
  the end of a grant never gives more access. The checks of a
  revocation in normal operation stay in force: the fence of the namespace,
  and the rule that the caller holds every action that the grant gives.
- the revocation of a join token of a runner pool
  (`POST /api/dustpan/v1/namespaces/{namespace}/runner-pools/{pool}/join-tokens/{id}/revoke`).
- the retire of a runner
  (`POST /api/dustpan/v1/namespaces/{namespace}/runners/{runner}/retire`), which also ends
  the live claims of the runner. The lists of the pools, the runners and the
  join tokens answer too, so that you can find the ID. The other routes of the
  runner management API answer 503 in maintenance mode.
- the disable of a sign-in provider, which also ends its sessions. A change of
  the provider that sets one more field, and the enable of the provider, stay
  refused.
- the delete of a sign-in provider that no principal uses
  (`DELETE /api/server/sign-in-providers/{id}`). A provider that a principal
  uses answers 409. A restore of older data does not bring the deleted
  provider back as an active provider: the restore disables it.
- the disable of a principal (`POST /api/server/principals/{id}/disable`). The
  grants and tokens of the principal stay, and the principal can not use them
  until an administrator enables it again. The check of a disable in normal
  operation stays in force: the caller holds every action that the grants of
  the principal give. The server refuses the disable of the last enabled
  break-glass account with 409 and the error code
  `principal.no-working-break-glass`, also in maintenance mode. Keep a second enabled break-glass account first
  (see [Keep a break-glass account](break-glass-accounts.md)).
- the expiry of a temporary administrator, which ends the record, disables the
  principal, revokes its grants and tokens and ends its group memberships.

A write that grants or widens access stays refused with 503. This includes a
new sign-in, a new session, a new token, a new grant and the enable of a
disabled principal. These writes stay refused too, because they can give more
access in some cases: the removal of a member of a group (a rule that forbids
the group could stop to match), the delete of a principal, a role or a group,
and the inactivity sweep.

A restore replaces the tokens, grants and principals with the data of the
backup, so it would bring back a token that you revoked in maintenance mode.
The server prevents this. It records each revocation that
it accepts in maintenance mode, and the restore applies the record again
after it swaps in the backup. The restore revokes the restored token, grant or
join token, retires the restored runner, disables the restored principal or
provider, and repeats the expiry of the restored temporary administrator, with
the time of the original revocation. A target that the backup does not hold
needs no change.

A restore that keeps the access tables applies the record again too. The
backup still brings the runners and the join tokens, so the restore retires
those runners and revokes those join tokens again.

The audit log of the backup replaces the audit log of the live data, so the
entries of the revocations in the stay are not in the log after the restore.
For each revocation that it applies again, the restore writes one entry in
`@server` with the action `maintenance:replay-revocation`. The entry names the
subject and the object of the original revocation and has the time of the
original revocation. A record in the journal that the restore can not apply (a
kind that the server does not know, or a target that is not an ID) changes
nothing and gets an entry with the outcome `denied`. The restore skips a
disable that would leave the restored data with no enabled break-glass
account. It keeps that account enabled and writes an entry with the outcome
`denied` and the reason `principal.no-working-break-glass` (see
[Keep a break-glass account](break-glass-accounts.md)). The restore stops
with the code `principal.no-working-break-glass` when it lowers the count of
working break-glass accounts and leaves fewer than two
(see [Other paths](break-glass-accounts.md#other-paths)).

A restore keeps the live runner handoff tokens and job sessions. It drops a
handoff token or a job session whose runner the backup does not hold, for
example a runner that joined after the backup. When it drops one or more, the
restore writes one entry in `@server` with the action
`restore:drop-runner-credentials`. The entry names the count of the dropped
handoff tokens, the count of the dropped job sessions and the ID of each
runner. It never names a token value or a session secret.

A backup does not hold the code that the server got from a Git host for the
jobs. A job with a commit that waits for a runner after the restore has no code.
When a runner takes it, no step runs. The job fails with the reason
`the source of this job is not on the server; start the job again`. Start these
jobs again. The server then gets the code from the Git host again.

The server records only the revocations of the current stay in maintenance mode. A
new enter starts a new stay. A revocation that you made in normal
operation, or in an earlier stay, belongs to the data that the restore
replaces. After a restore, check the tokens that you revoked before the stay,
and revoke them again if the backup brings them back. No console session
comes back, because a restore ends every session. Runners and join tokens do
not need this check on the same server (see
[Check the runners after a restore](#check-the-runners-after-a-restore)). A
restore by a caller without `server:restore-access` keeps the live tokens,
grants and principals, so it keeps every revocation.

## Restore a backup of a dev installation

A backup of an installation that `opendustpan dev` made has the kind `dev`. It holds the person `dev:admin`, with the role of the site administrator, and maybe its sessions and tokens. A dev backup in a production installation brings these into it.

Three layers stop that:

- A production installation refuses to restore a backup of the kind `dev`. The restore answers status 409, before it enters maintenance mode, and it changes nothing:

  ```text
  This installation is a production installation. The backup is from a dev installation. We do not recommend this restore. To restore it, start the server with `--unsafe-allow-restoring-dev-installation-backups-into-production`.
  ```

  A check-only restore gets the same refusal. A dev installation restores a dev backup as before. A dev installation also restores a production backup. The answer then carries the warning `production-backup-into-dev`: a restore puts the tokens of the backup into a dev data directory and ends its sessions.
- A restore into a production installation deletes the dev data from the staged data before it swaps, whatever the manifest says. The manifest is not signed, so the staged data decides. The restore deletes the people with the subject prefix `dev:` in any letter case, and their grants, group memberships, sessions and tokens. It deletes the sign-in provider with the ID `dev`. It deletes the dev subjects from the approvers of approval rules, approval defaults and ownership rules. A backup that holds such data and is not allowed is refused, and the live data stays as it was.
- A production server refuses a session or a token of a person with the prefix `dev:`.

To restore a dev backup into a production installation, start the server with the flag `--unsafe-allow-restoring-dev-installation-backups-into-production`. The flag has no environment variable and no configuration file key, and no API sets it. The server writes one warning to the log at each start with the flag. The restore then goes on and deletes the dev data. The answer of the restore carries the warning `dev-backup-into-production`:

```text
This restore deleted the dev users and their grants. Things that depend on them may break. We do not recommend this restore.
```

A check-only restore carries the warning `dev-backup-would-remove`. Its text says that the restore would delete the dev users, and that the check changed no data.

An approval rule can lose its last approver. The restore then writes the value `!no-approver` as its approver. Nobody can meet that rule, and the gate refuses the change that it covers until a person changes the rule.

`opendustpan restore` reads the manifest first. It prints a notice before it starts the restore of a dev backup. The answer of a restore lists the warnings, and the answer of a check-only restore also shows the dev data that the restore would delete:

```text
restore rst-aaa succeeded
warning: This restore deleted the dev users and their grants. Things that depend on them may break. We do not recommend this restore.
dev data: 1 principals; grants 1, principals 1, sessions 1
```

The restore stores a report of the deletion in its record. It writes one audit entry for each deleted principal, up to 100, and one entry for the other principals. It writes one entry for each class of data that no principal owns. If an audit entry cannot be written, the restore still ends as finished, and the answer carries the warning `audit-append-failed`. The audit log keeps its entries: the restore deletes no audit entry.

## Upgrade the server

Run the upgrade check before an upgrade. It asks the server for its version and the schema version of its database. It writes nothing. Only the server opens the database. The token comes from `DUSTPAN_ADMIN_TOKEN` or from the file in `DUSTPAN_ADMIN_TOKEN_FILE`. It never comes from a flag.

```sh
opendustpan upgrade check --server https://dustpan.example --ca-file ca.pem
```

The command takes only `--server` and `--ca-file`. Against a local server with no pending migration the output reads, for example:

```text
binary version: dev
server version: dev
database schema version: 168
binary schema version: 168
schema minimum binary version: v0.1.0
pending migrations: none
running journaled updates: 0
warning: this binary is a dev build. It ignores the minimum binary version of the database schema.
warning: the server runs a dev build. It ignores the minimum binary version of the database schema.
verdict: up to date
```

The command prints the binary version, the schema version of the database and the schema version that the binary needs. It then prints the minimum binary version of the schema and the names of pending migrations. It ends with one verdict: `up to date`, `upgrade possible`, or `cannot start`. The verdict is `cannot start` only when the binary version is below the minimum binary version of the schema. A schema can record migrations that the binary does not know. The verdict is then `up to date` when the binary is at or above the minimum: the binary starts on it and applies nothing. The exit code is 0 for the first two verdicts and 1 for the third and for errors. When migrations are pending, it says to back up the database first and that no downgrade path exists. When the server runs without a key-encryption key, or is too old to report one, the command also prints a warning. The warning names `--key-encryption-key-file` (`DUSTPAN_KEY_ENCRYPTION_KEY_FILE`), `DUSTPAN_KEY_ENCRYPTION_KEY` and the command `opendustpan key generate --out <path>`. Set a key before the upgrade.

Back up the database before each upgrade. `serve` applies pending migrations at start.

`serve` and `dev` refuse a SQLite database file that the group or others can access. They check the database file, `<path>-wal` and `<path>-shm`. A database that an earlier build made can have mode 0644, for example the file `/data/dustpan.db` of the container image. The server never changes a mode itself. Stop the server and use one of these fixes:

1. Run `chmod 600` on each of the three files that exist, for example `chmod 600 /data/dustpan.db /data/dustpan.db-wal /data/dustpan.db-shm`.
2. Change the mount permissions of the volume (Docker or Kubernetes) so that only the owner can access the files.

A restore through the API makes the same check of the live database. It refuses when the mode became wider, or the file got a second hard link, after the start of the server. It then changes nothing in the live database, and the restore ends failed at once. The error of the restore gives the fix, and the server log names the file. For a wider mode, run `chmod 600 <file>`. For a second hard link, for example from a backup tool, run `find / -samefile <file>` and delete the other links. Then start the restore again.

If you accepted the risk and cannot change the mode, start `serve` with `--database-allow-wide-file-mode` (`DUSTPAN_DATABASE_ALLOW_WIDE_FILE_MODE=true`). The flag is off by default. At each start, the server then writes one warning for each such file, with its mode. The warning names the `database file`, the `-wal file` or the `-shm file`, not the path. The start log shows the setting. The flag does not change the other checks. The server still makes a new file with mode 0600. It still refuses a file that is not a regular file. It still refuses a link in place of the `-wal` or `-shm` file. It still refuses a staged restore file with a wider mode. The flag does not apply to `dev` or to the host command. See [`--database-allow-wide-file-mode`](../reference/configuration.md).

`serve` refuses a database that records a schema version below 168, the baseline schema version. The baseline migration replaced every migration before it, so no binary can upgrade such a database. The error names both versions. Start the server on an empty database. The upgrade check gives the verdict `cannot start` for such a database and names the baseline.

The database records the SHA-256 of each migration. Until the first tag, a change to the schema edits the baseline in place. A build with another version of the baseline refuses the database at start, and names both values. `serve` says to restore a backup of the same build, or to set `--database` to a new database. It never offers a reset. An untagged build has no upgrade path. The upgrade check cannot see an edit of the baseline, because the name of the file does not change. For a dev data directory, run `opendustpan dev reset`, as the [dev server guide](dev-server.md#start-again-after-a-schema-change) shows.

### Minimum binary version

The schema records the oldest binary version that can use it: the minimum binary version. A migration that deletes or narrows a table or a column raises the minimum. A schema from before the minimum column records no minimum. A binary starts on a schema when its version is at or above the minimum, also when the schema is newer than the binary. It then applies no migration. A binary below the minimum does not start. The error names the binary version and the minimum, and it changes nothing in the database.

A binary version is `MAJOR.MINOR.PATCH`, with or without a `v`. A version that `git describe` makes, for example `v0.2.0-3-gabc1234-dirty`, counts as its tag `v0.2.0`. A pre-release, for example `v0.2.0-rc.1`, is below its release `v0.2.0`. A build with no release version (`dev`, an empty version or a commit hash) counts as newer than every release. No minimum stops it. The server refuses to start with any other version, so a wrong version stamp cannot skip the minimum. A binary also refuses to apply a migration whose minimum is above its own version.

A recorded minimum is always `vMAJOR.MINOR.PATCH`. Older binaries refuse a minimum in any other form, so this form does not change. When such a build starts on a schema with a minimum, it logs the warning `dev build ignores the minimum binary version of the database schema`. The upgrade check prints a warning when the command or the server is such a build.

For several nodes, start one new node first. The first new node migrates the database. An older node that still runs does not stop. Its next start fails only when the new schema raised the minimum above its version. Then start the other new nodes.

Do not start an upgrade while a restore runs. Do not start a restore while nodes of two versions run. Wait until each node runs the new version. A node of an older version can end the restore of a newer node. It can then leave maintenance mode, also when nobody checked the restored data.

The project supports no downgrade. There are no down migrations. To go back, restore the backup made before the upgrade through the API. Then start the older binary. When the older binary is below the minimum binary version of the schema, it refuses to start. The error names the binary version and the minimum.

## Run the mixed-version matrix

A rolling deploy runs the new binary and the binaries of the last releases on
one database. The matrix proves that the new schema serves them: the last 2
release tags that are ancestors of HEAD run next to the new binary, and the
real Pulumi CLI and OpenTofu write through each old binary.

Run the matrix before a release:

```sh
make mixed-version-test
```

The matrix runs on SQLite and on PostgreSQL. Set `DUSTPAN_TEST_POSTGRES_URL`
to add the PostgreSQL runs. On SQLite one binary serves the file at a time:
the current binary stops, the old binary takes the file, the CLIs write
through it, and the current binary starts again. On PostgreSQL the old binary
and the new binary serve at the same time, and one database also starts the
old binary first, to prove both start orders.

The matrix prints the tags that ran, with their count:

```text
mixed-version matrix ran over 2 tags: v0.1.0, v0.2.0
```

Before the first tag no release tag exists. The matrix then reports zero old
binaries, writes a warning to the workflow run, and runs the same steps
against a second process of the current binary. It never skips the step
silently.

Each release tag must hold the minimum binary version check. A tag without
the check gives no refusal signal, so the matrix fails and names the tag.

A shallow clone hides the tags. When the clone is shallow and shows no
release tag, the matrix fails instead of reporting zero old binaries. Run
`git fetch --tags` before the run.

### Errors of the matrix

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| An old binary refuses its writes on the new schema. | The old binary read a higher minimum row and refused its own writes with error code `schema.binary-below-minimum`. Rebuild the binaries and run the matrix again. | `make mixed-version-test` |
| No release tag is reachable, and the clone is shallow. | The harness fails loudly and names the missing tags, because a shallow clone can hide a tag that exists. | `git fetch --tags` |
| No ancestor v* tag exists. | The matrix reports zero old binaries and runs the same steps against a second process of the current binary. Run `git fetch --tags` with full history before the run, to prove that no tag exists. | `git fetch --tags` |
| A release tag does not build or does not start. | The failure names the tag and the log line that explains it. | `make mixed-version-test` |

## Release checklist

Before a tag goes out, copy the migration set of the tag into the test
data. The schema upgrade test then covers upgrades from that tag without
git. Run for the tag, for example `v0.1.0`:

```sh
./scripts/copy-tag-migrations.sh v0.1.0
```

The script copies `internal/store/sqlite/migrations/*.sql` and
`internal/store/postgres/migrations/*.sql` of the tag, with their `.sql.sha256`
hash files, into `testdata/tag-migrations/<tag>/` of each store adapter. The
frozen test checks each copy against its hash file, so no hash is recorded by
hand. Commit the copies in the same change. Then run the schema upgrade tests
and `make upgrade-test`.

## Known limit

Restore reads each backup file through gzip with no size bound. The server
does not stop a file that expands far beyond its size. Keep backups in a
store that only the operator can write. The files then come from the
operator's own store, not from a source that others can change.

## What this guide does not cover

These items are not in this release.

- Backup schedules and retention.
- Backups of one namespace.
- GCS and Azure targets.
- A public backup format.
- Encryption of the whole backup.
- Restore of one unit.
- Restore into another installation.
