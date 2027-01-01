# Run several instances

This guide gives the rules for several `opendustpan serve` processes on one PostgreSQL database and one S3-compatible bucket.

The [high availability guide](high-availability.md) gives the supported layout and what the server does when a part stops. Use this guide for the settings and the details. The [architecture guide](architecture-and-sizing.md) shows the design.

## What each instance shares

Give each instance the same values for these settings.

| Setting | Rule |
| --- | --- |
| `DUSTPAN_DATABASE` | One PostgreSQL database. SQLite holds one instance only. |
| `--blob-store` (`DUSTPAN_BLOB_STORE`) | One S3-compatible bucket and prefix, `s3://<bucket>[/<prefix>]`. The `fs` store is on the disk of one host. The [S3 guide](s3-blobs.md) shows the endpoint, region and credential settings. |
| `--installation` (`DUSTPAN_INSTALLATION`) | One installation name. |
| `DUSTPAN_KEY_ENCRYPTION_KEY` or `DUSTPAN_KEY_ENCRYPTION_KEY_FILE` | One key-encryption key. |
| `DUSTPAN_ADMIN_TOKEN` or `DUSTPAN_ADMIN_TOKEN_FILE` | One list of bootstrap admin tokens, in the same order. |
| `--backup-target` (`DUSTPAN_BACKUP_TARGET`) | One S3-compatible bucket, `s3://<bucket>[/<prefix>]`. |
| `--public-url` (`DUSTPAN_PUBLIC_URL`) | The URL of the load balancer. |
| `--oidc-*` settings and `DUSTPAN_OIDC_CLIENT_SECRET` | One set of sign-in providers. |
| `--audit-chain`, `--audit-signing-key-file`, `--audit-verify-keys-file` | One audit chain setting and one signing key. To change the key, see [The audit signing key](#the-audit-signing-key). |

The [configuration reference](../reference/configuration.md) gives each setting.

## The key-encryption key

Make the key one time. Give the same value to each instance.

```sh
openssl rand -base64 32
```

Set the value in `DUSTPAN_KEY_ENCRYPTION_KEY`, or in a file that `DUSTPAN_KEY_ENCRYPTION_KEY_FILE` names on each host. Keep the key outside the database and the backup target.

Give each instance the same key. The server makes no key, so an instance with a different key file cannot read a secret that another instance encrypts.

The key-encryption key also opens the session keys in the database (see [Session keys](session-keys.md)). Each instance signs the file addresses of the OpenTofu registry with a key of that ring. So `tofu init` through the load balancer can download a file from any instance. An address is valid for 300 seconds, and each instance accepts 60 more seconds for the difference between the clocks. Keep the clocks in sync (see [Clocks](#clocks)).

A start with a different key stops with an error. The first start of an installation wraps a session key with the key-encryption key. So the server can compare the keys before the database holds a secret. The error names the ID of the key that the database needs. Start the instance with the key that wrapped the database. No command rewraps a database yet. On a new installation, several instances can start at the same time. One of them stores the first session key, and an instance with a different key stops with this error.

## Bootstrap admin tokens

Give each instance the same tokens in the same order. The server gives the subject `admin` to the first token, `admin-2` to the second token, and so on. The server checks the holder of an OpenTofu lock by subject. With another order, one token gets another subject on each instance. A lock that one instance gave can then fail on another instance.

So the database keeps a record of the tokens that each position had. Each start compares its list with the record, before it answers a request:

- A token that is recorded for the same position passes.
- A new token at a position is a replacement. The start records it and writes an audit entry.
- A token that is recorded for another position stops the start. The error gives both positions and the ID of the record. It never holds the token.

A listed token that is not the newest one of its position also passes. The start then writes a warning with the position and the ID of the record. During a change of the token this is normal. After the change, the warning shows an instance that still has the old token.

The record holds an Argon2id hash of each token with a random salt of the installation, never the token. No API answer, log line, audit entry or OpenDustpan backup holds the hash or the salt. A dump of the database, for example with `pg_dump`, and a copy of the SQLite file hold both. Protect them like the database. A position keeps its last 8 tokens. A list can have at most 32 tokens.

The record is empty on a new database and after you delete its rows. The next start then writes it with its own list. A restore of a backup keeps the record of the live database.

A change to the list needs a restart of each instance. The API shows the record:

```sh
printf 'Authorization: Bearer %s\n' "$DUSTPAN_ADMIN_TOKEN" | curl -H @- https://dustpan.example/api/dustpan/v1/bootstrap-tokens
```

### Replace a token

Change the token at its position on one instance and restart it. Then do the same on the next instance. The old token and the new one sign in as the same subject, so an OpenTofu lock stays valid. Until the last instance has the new token, an instance can get a request with a token that it does not know. That request answers 401. The request did nothing, so send it again.

### Delete a token

Delete the last token of the list, or replace a token in the middle with a new token that you do not keep. When you delete a token in the middle, each later token moves one position, and the start refuses the list.

### Change the order

A new order gives the tokens new subjects. An OpenTofu lock of an old subject then needs a forced unlock.

1. Stop each instance except one.
2. Delete the record of each token that moves with `DELETE /api/dustpan/v1/bootstrap-tokens/{id}` on the last instance. The request needs the action `server:manage-settings` and writes an audit entry. With an `Idempotency-Key` header, a retry after a timeout is safe. In maintenance mode, send the request without this header, or the server answers 503 and deletes nothing. While the setting [`freshAuthEnabled`](approval-rules.md#the-setting-freshauthenabled) is on, it also needs a console session with a recent sign-in, and an access token answers 403.
3. Stop the last instance.
4. Change the list, and start each instance.

An instance that restarts with the old order between these steps records the old order again.

## The audit signing key

With `--audit-checkpoints` on, an instance that finds a checkpoint of a key that it does not know reports a changed audit log. The other instances then stop signing too, until a new [epoch](audit-log.md#clear-the-alarm) starts.

So the database keeps a record of each public key that signed. Each start must know every recorded key, as its signing key or as a key of `--audit-verify-keys-file`. Else the start stops before it answers a request, and it marks nothing as changed. This applies also to a single server. A start compares two times. The first comparison comes before the start changes the database. So an instance with a wrong key or a wrong list of tokens changes nothing for the other instances. The second comparison is the last step of the start and records the new key. A start that a step refuses, also for the admin tokens, leaves no new key in the record.

The record is empty on a new database, until the first start with `--audit-checkpoints` on, and after you delete its rows. The next start then records its own key and compares it with nothing.

Change the key in this order:

1. Make the new key and get its public key. The [audit log guide](audit-log.md#change-the-signing-key) gives the commands.
2. On each instance, add the new public key to the file that `--audit-verify-keys-file` names, and restart the instance. Finish this step on every instance before you continue.
3. On each instance, add the old public key to that file, change the signing key, and restart the instance.
4. Keep the old public key in the file. The old checkpoints need it.

The record cannot show an instance that already runs. If you leave out step 2 on one instance, that instance reports a changed audit log when another instance signs with the new key.

A start in the wrong order gives this error:

```text
--audit-verify-keys-file (DUSTPAN_AUDIT_VERIFY_KEYS_FILE): a recorded audit signing key is not known: 21fe31dfa154a261 (recorded by server-a): compare each key ID with the line "audit checkpoints are on" in the start log of the named instance before you trust the key, then add each public key at the end of this text as a line of that file, and start again: 11qYAYKxCrfVS/7TyWQHOg7hcvPapiMlrwIaaPcHURo=
```

Before you add the key, compare its key ID with the line `audit checkpoints are on` in the start log of the named instance. A person who can write to the database can add a key to the record, with any instance name. The server therefore never takes a key from the record by itself. If no start log has the key ID, do not add the key: find out who wrote the row. The error shows at most 4 keys and the count of the others.

`GET /api/dustpan/v1/audit-signing-keys` lists the recorded keys. A return to an earlier key needs no other step: each instance knows both keys.

### Forget a signing key

If you must not know a recorded key again, do these steps:

1. Start each instance with `--audit-checkpoints=false` and without `--audit-signing-key-file` and `--audit-verify-keys-file`. With checkpoints off, `serve` does not start while one of the two is set.
2. Delete the record with `DELETE /api/dustpan/v1/audit-signing-keys/{id}`. The request needs the action `server:manage-audit` and writes an audit entry. With an `Idempotency-Key` header, a retry after a timeout is safe. In maintenance mode, send the request without this header, or the server answers 503 and deletes nothing. While the setting [`freshAuthEnabled`](approval-rules.md#the-setting-freshauthenabled) is on, it also needs a console session with a recent sign-in, and an access token answers 403.
3. Start each instance with checkpoints on. Set `--audit-signing-key-file` again, and `--audit-verify-keys-file` if you had it, without the deleted key in each of them.
4. [Start a new epoch](audit-log.md#clear-the-alarm), because the checkpoints of the deleted key do not pass the check. If the deleted key started an epoch before, that epoch does not pass the check either, and the request fails. The answer is then 500 and does not name the cause. The server log has the line `audit checkpoint does not match` with the first epoch object that fails. In that case, write down the highest epoch number under `audit-checkpoints/epochs/` in the blob store. Then delete each epoch object of the deleted key. An epoch object is a JSON file, and its field `keyID` names the key. Send the request again until its answer has a higher number.

The server that answers the request refuses the key that it signs with itself: 409 with the code `agreement.key-in-use`. It cannot know the keys of the other running instances. If you leave out step 1 on another instance, that instance continues to sign with the deleted key. An instance that does not know the key then starts, and it reports a changed audit log.

## Repair the record

A start stops when it cannot use a row of the record. The error names the table and the ID of the row. A start also stops when the recorded tokens have no salt, or have another salt or cost than the stored one. The server then cannot compare the tokens. No server repairs this by itself.

Find out first who changed the row. The statements below write no audit entry, so write down what you deleted and why. On PostgreSQL, the tables are in the schema with the suffix `_control`: `public_control` when the database uses the schema `public`. Stop each server first. An instance that a supervisor starts again and again counts as running, so stop it in the supervisor, on PostgreSQL too. Run the statements in the given order. A start between the two statements for the salt and the tokens then refuses and records nothing.

Delete one damaged row. Use the table and the ID of the error.

PostgreSQL:

```sql
DELETE FROM public_control.bootstrap_tokens WHERE id = 'bat-0123456789abcdef';
DELETE FROM public_control.audit_signing_keys WHERE key_id = '0123456789abcdef';
```

SQLite:

```sql
DELETE FROM bootstrap_tokens WHERE id = 'bat-0123456789abcdef';
DELETE FROM audit_signing_keys WHERE key_id = '0123456789abcdef';
```

When the salt is lost, different or damaged, delete all recorded tokens and the salt. Do the same when the error says that the ID of a token row is not allowed. First make sure that each instance has the same tokens in the same order, because the next start compares its list with nothing.

PostgreSQL:

```sql
DELETE FROM public_control.bootstrap_token_hashing;
DELETE FROM public_control.bootstrap_tokens;
```

SQLite:

```sql
DELETE FROM bootstrap_token_hashing;
DELETE FROM bootstrap_tokens;
```

When the error says that the ID of a signing key row is not allowed, delete all recorded signing keys. First make sure that each instance knows the public key of each other instance.

PostgreSQL:

```sql
DELETE FROM public_control.audit_signing_keys;
```

SQLite:

```sql
DELETE FROM audit_signing_keys;
```

Then start the instances again. The first start records its own signing key and its own tokens.

## Sign-in sessions

Console sessions live in the database. Each instance accepts a session that another instance made. No session setting exists.

Give each instance the same sign-in providers and client secrets. The browser returns from the identity provider to the URL in `--public-url`. The load balancer can send that request to any instance.

## Clocks

Keep the clocks of all instances and of the database in sync, for example with NTP. Keep the difference between two of these clocks below 30 seconds. If you give a runner pool a lease shorter than 90 seconds, keep the difference below one third of that lease.

The lease of a Pulumi update uses the clock of the database only. A wrong clock on one instance does not end the lease early and does not keep it.

These decisions still use the clock of the instance that serves the request:

| Decision | What a difference between the clocks does |
| --- | --- |
| Lease of the claim of an OpenTofu apply that no job runs | The client renews the lease of 90 seconds each 30 seconds. An instance that is 60 seconds ahead ends the claim of an apply that runs. After one missed renewal, 30 seconds are enough. Another apply can then get the claim. |
| Job token | An instance that is 60 seconds ahead refuses the token of a job that runs. This is the value for a lease of 90 seconds. After one missed renewal, 30 seconds are enough. An instance that is behind accepts the token for longer. |
| Proof of a runner | An instance refuses a proof with a time more than 60 seconds from its clock. With a difference of more than 60 seconds, two instances can accept the same proof. |
| File address of the registry | One instance makes the address, and another one can serve the file. If the first one is more than 60 seconds ahead, the second one refuses the address. If the first one is behind, the address ends earlier. |
| Access token, console session, code of a sign-in or a password reset, join token of a runner | The end moves by the difference. |
| Grant with an expiry, break-glass pass, quota reservation, freeze window | The end moves by the difference. |

## The public URL

Every instance serves the same public URL (`--public-url`).
A process that listens on an address that is not loopback with plain HTTP needs an `https` `--public-url`, `--tls-cert` and `--tls-key`, or `--allow-plain-http`. Else `serve` refuses to start.
The check reads `--public-url` for each component, also for a process that runs `worker` without `api`.

The Pulumi CLI records the server URL in the secrets-manager configuration of each stack when the stack is made. A stack cannot read its secrets through a different URL.

To change the URL, use one of these methods:

- Keep the old host name as an alias at the proxy.
- Run `pulumi stack change-secrets-provider` for each stack. This may need the old URL to stay reachable while it runs.

## Run the components in separate processes

A process runs one or more components. The `--components` flag (`DUSTPAN_COMPONENTS`) selects them. The default is `all`.

| Component | What it runs |
| --- | --- |
| `api` | Each HTTP route: the Pulumi Cloud-compatible API, the TFE-compatible API, the tool-neutral APIs, the installation API and the console files. It starts a durable operation, but it never claims one. |
| `worker` | The durable operations, the job schedules, the audit shipper and the audit chain check. |

```sh
opendustpan serve --components api      # scale this for HTTP capacity
opendustpan serve --components worker   # scale this for background work
```

An unknown name stops the start. The error names the valid components: `all`, `api` and `worker`.

Each process, whatever its components, runs the store, the key-encryption key check, `/health/live`, `/health/ready` and the metrics route. Each process migrates the database at start, under a lock, so the start order of the processes does not matter. A process that runs `worker` without `api` listens on its port for the probes and the metrics route only. Each other route answers 404. Send client traffic only to `api` processes.

The module switches of the installation apply to each component. The capabilities document lists modules, not components.

### Flags that a component does not read

Some flags matter to the `api` component only. For example, `--console-dir`, `--public-url` and `--oidc-*` matter to `api`. A process that runs `worker` without `api` ignores them, and it does not bind the sign-in providers. The `worker` component reads the other flags too. For example, `--allowed-origins` sets the CORS rule of the metrics route that a `worker` process serves. `--trusted-proxies` and `--trusted-proxy-header` set the client address in its request log. `--soft-delete-retention` sets the end of the retention that `api` records and that `worker` deletes at. `--audit-sink` names the sinks that `api` lists and `worker` ships to. Give these flags to each process. The start log has one line for each such flag, `setting has no effect: no selected component reads it`. The flag does not stop the start. Give each process the same settings if you want one configuration for all processes.

### Readiness

`/health/ready` answers for the components of the process and lists each one with its state in the field `components`. The fields `status` and `failed` keep their meaning: `failed` names each check that failed, and is absent when none failed. `/health/ready/api` and `/health/ready/worker` answer for one component. A component that the process does not run answers 404.

- `api` is ready when the store and the blob store answer, and the PostgreSQL database accepts writes.
- `worker` is ready when the store answers, the PostgreSQL database accepts writes, and its claim loop ran in the last 2 claim intervals. A claim interval is the longer of the poll period and the lease period.

When you configure audit sinks, the API checks the shared cursors on the database clock.
With a sink configured, the installation settings show the read-only limit in `audit-sink-max-lag-seconds`.
Callers with `caller:read` can also read `auditSinkMaxLagSeconds` from `GET /api/dustpan/v1/capabilities` during an outage.
If the oldest entry waiting for any sink is more than 300 seconds old, the probe answers 503 with `sink-lag` in `failed`.
A failed cursor or clock read also fails the check. The worker keeps shipping entries.
Check the sink destination and the worker logs. Once all sinks are within the limit, the API waits for 30 seconds of successful probes before it returns to service.
Each API process tracks its own recovery period.

The API reads the stored audit chain state on each probe. The probe answers 503 with `chain-gate` in `failed` when one of these occurs:

- The read fails or takes longer than the probe timeout.
- The stored state is not `on` or `off`.
- The `--audit-chain` setting of the process differs from the stored state, and no change waits for approval.

The body names the check only. The server writes the log entry `audit chain readiness check failed` with the reason (`read-failed`, `deadline-exceeded`, `unknown-state` or `setting-mismatch`), the setting and the stored state. It writes one entry each time the reason changes. To see the stored state, run `opendustpan audit-chain status --server https://dustpan.example`. Then restart the process with `--audit-chain` set to the stored state, or approve the change in the console.

While a change of the audit chain waits for approval, the body of the `api` component shows `"audit-chain": "waiting"` in the field `info`. The probe still answers 200 if the other checks pass. Use a recent console sign-in to [approve the change](audit-log.md). The command `opendustpan audit-chain approve` prints instructions and exits with an error. It sends no approval request. The approval needs the `api` processes in the pool of the Service. The Helm chart probes `/health/ready`.

`/health/live` is the same for each component: it answers when the process runs, and it does not check the claim loop.

### Stop an instance

When an instance gets SIGTERM, it does these steps in this order:

1. `/health/ready` and `/health/ready/{component}` answer 503 at once. The body names the failed check `draining`. The answer holds a `Retry-After` header with the drain period in whole seconds, from 1 to 15. `/health/live` still answers 204.
2. The `worker` component gives back the claim of each durable operation that it runs, and it stops the work. With no wait for the end of the lease, another `worker` process then claims the operation at its next poll. The give-back checks the claim token in the database. It never gives back a claim that another instance took.
3. The instance keeps serving all requests that do not start a durable operation for a drain of 10 seconds. A load balancer with a health check on `/health/ready` takes the instance out of its pool in this time. The length of the drain is constant, and no flag changes it.
4. The instance closes the listener and waits at most 30 seconds for the requests in flight. A request that began before the signal gets its answer.

During the drain, a request that starts a durable operation answers 503. These requests start a backup, a restore, a store check, a job or a drift check, fire a trigger or approve an audit chain change. The answer holds the error code `instance.draining` and a `Retry-After` header. The client retries on another instance.

The drain and the wait together are at most 40 seconds. The Helm chart waits 15 seconds in `preStop` before the signal, and it gives the pod 60 seconds. If you run the instance in another way, give it at least 50 seconds between SIGTERM and SIGKILL. The drain and the wait take 40 seconds, and 10 seconds are margin.

### No worker

With `api` processes only, nobody runs the background work. Four signs show that:

- `/health/ready/worker` of a `worker` process answers 503 when its claim loop stops.
- The metric `dustpan_worker_silent_seconds` shows the time since a worker last claimed work or renewed a claim.
- The metric `dustpan_oldest_unclaimed_operation_age_seconds` shows how long the oldest unclaimed operation or due schedule waits. It is 0 when none waits. It does not decide the refusal below. A long job, or a schedule that an older worker does not know, leaves work unclaimed while the workers run.
- `GET /api/dustpan/v1/worker` of the installation API shows `silentSeconds` and lists each due schedule and each operation that no worker claimed for more than 2 lease periods. It needs the action `server:observe`.

Each worker records a heartbeat in the store when it claims work or renews a claim. The heartbeat holds the lease period of the worker. The `api` process reads the time of the store, not its own clock. It also reads the lease period of the worker, not its own lease period. Suppose no worker claimed or renewed a claim for 2 lease periods of the worker. Then the `api` process refuses each request that inserts a durable operation. It answers 503 with the error code `worker.absent`. These requests start a backup, a restore, a store check, a job or a drift check, fire a trigger or approve an audit chain change. The error says: `start a worker with opendustpan serve --components worker`. Other requests stay as they are. A process that runs `all` or `worker` never refuses a start for this reason. An `api` process counts the 2 lease periods from the time it began to watch. So it never refuses a start right after it began. A start of a process never fails a restore that another instance runs. A start that sends an existing Idempotency-Key also needs a worker. When no worker runs, the server answers 503 with `worker.absent` and does not replay the first answer.

`GET /api/dustpan/v1/components` lists the components of the process that answers.

A restore is a durable operation too. The `api` process that took the request stores it, and a `worker` process runs its steps. The worker loads the backup into a staging area and checks it. Then it enters maintenance mode, takes the backup of the live data and copies the blobs. Then it swaps the staged data into the live data, checks the restored data, leaves maintenance mode and drops the staging area. Each step records its result in the database. When the instance that runs a restore stops, another `worker` process continues the restore after the lease ends, from the step after the last recorded step. A restore that fails after the swap keeps maintenance mode until another restore passes its checks or an authorized operator makes an explicit leave. Run at least one `worker` process with enough time and memory for a restore, or the restore waits. Any instance answers the state of a restore, and any instance takes a cancel before the swap.

A backup is a durable operation. The `api` process that took the request stores it. A `worker` process runs it and renews its claim while it works. A start, a restart or a rolling update of an instance never fails a backup that another instance runs. When the instance that runs a backup stops with SIGTERM, it gives the claim back, and another `worker` process continues the backup at once. When the instance dies with no clean stop, another `worker` process continues the backup after the lease ends. The lease is 30 seconds by default. Run at least one `worker` process, or the backup waits. Any instance answers the state of a backup, because the state is in the database.

Each run of a backup writes to its own directory in the target: `backups/<id>/<attempt>/`. The attempt is the number of the claim of the run. A run that lost its claim can write or delete only in its own directory. It never changes the directory of the run that finished the backup. Each put under `backups/` and each delete reads the claim again right before the call. A copy under `blobs/` does not read the claim. The copy keeps the first object and checks it against the live bytes.

The finish step checks the size and the checksum of each file of its directory. A file that is missing or short fails the backup. After the check passes, the holder writes `backups/<id>/live.json` with the attempt of the row. It writes the pointer before the fenced commit of the row. It re-checks the claim right before the put. This file names the attempt of the finished backup. A read of the backup, a check and a restore use only the directory that `live.json` names. A backup with no `live.json` is not complete.

Then the same instance deletes the other attempt directories of the same backup. It runs only after the pointer names the attempt that the row records. It checks its claim before each delete. It keeps the directory of the row attempt and the pointer itself. When the pointer and the row differ, it deletes nothing. A takeover leaves one old directory until this cleanup runs. A backup that never finishes leaves its directories in the target. The server has no retention for backups. Delete these directories by hand when you do not need them. Find them under `backups/<id>/`.

## Roll out a new release

You can replace the instances of one installation one at a time. Do not start an upgrade while a restore runs. Do not start a restore before all instances run one version. A release can set a minimum binary version in the schema. An instance with a binary below the minimum must stop writing, because the schema no longer holds what that binary needs.

Each instance writes one row at start-up: its instance ID, the version of its binary and its start time. A clean stop deletes the row. The row is not a lease. Nothing renews it, and nothing reads it to decide that an instance is live. An instance that dies without a clean stop leaves its row.

### A changed interval of a schedule

A release can run a background job more or less often than the release before it. The interval is one value for the installation: the last start sets it for all instances. When a start changes the interval, the server logs this warning:

```text
level=WARN msg="this start changed the interval of a schedule for all instances" schedule=inactivity-disable old_interval=7h0m0s new_interval=1h0m0s instance_id=ins-...
```

The worker can write this line up to 1 minute after its start. The server also writes an entry to the installation log. See [Schedule interval entries](audit-log.md#schedule-interval-entries).

One warning for each schedule after an update needs no action. If the warning comes back with the two intervals swapped, an instance of the other version started again. Finish the update, so that all instances have one version.

A version without this warning changes the interval too, but its log has no line about it. So the same warning can come back, with the same two intervals, each time that an instance of this version starts after such an instance.

### Give each instance a stable name

By default, each start makes a new instance ID. So an instance that stops after a crash, an out-of-memory kill or a container restart leaves its row. Set `--instance-name` (`DUSTPAN_INSTANCE_NAME`) to give an instance a stable name. The row of the instance then uses the name in place of the instance ID. When the instance starts again with the same name, it replaces its own row, so no old row stays.

```sh
opendustpan serve --instance-name=server-a
```

A name has 1 to 64 lowercase letters, digits, dots and dashes. It starts and ends with a letter or a digit, and it does not start with `ins-`. The server refuses any other value at start and names the flag.

The Helm chart sets the name to the pod name. A pod name stays the same when its container starts again. A pod that Kubernetes moves to another node gets a new name, so its old row stays. Delete that row as the next section shows.

Give each instance its own name. Two instances that run with the same name use one row. The start of one replaces the row of the other. The clean stop of one deletes it. The start log line `instance` shows the instance ID and the ID of the row (`version_row_id`). When a start replaces a row with the same name, the server writes one log line. The line gives the start time and the binary version of the replaced row. The leases and the claims of an instance keep the instance ID of each start, so two instances with one name never share a lease.

### List and delete the rows

`GET /api/server/instances` lists the rows, oldest start first. It needs the action `server:read-instances`.

```json
{"instances": [{"id": "ins-4q2n7xk5b6d3m1p0a8wz", "binaryVersion": "v0.3.0", "startedAt": "2026-10-20T08:00:00Z"}, {"id": "server-a", "binaryVersion": "v0.3.0", "startedAt": "2026-10-20T08:05:00Z"}]}
```

`DELETE /api/server/instances/{id}` deletes one row and answers 204. It needs the action `server:delete-instance`. It writes one entry in the audit log of the installation (the scope `@server`), with the action and the ID in the value path `/instances/{id}`. It does not stop the instance. Use it for the row of an instance that died.

The request needs a running instance. A binary below the minimum cannot write. An administrator can still delete an instance row with `DELETE /api/server/instances/{id}` through an instance that runs a binary below the minimum. When a dead instance blocks a migration, the new instance fails to start, and no instance answers the request. Start one instance of the old binary, at or above the current minimum. Delete the row, stop that instance, and start the new instance again.

These checks use the minimum:

- **Writes.** Each write of an instance compares the version of its binary with the highest minimum in the schema. A binary below the minimum fails the write in its own transaction. The Pulumi CLI, OpenTofu and the API get 503. The error code is `schema.binary-below-minimum`, and the text names both versions: `binary version v0.3.0 is below v0.4.0, the minimum binary version of the database schema, so this instance cannot write: stop this instance and run version v0.4.0 or later`. Reads still work. The row delete at a clean stop still works.
- **Background work.** An instance with a binary below the minimum does not claim or run background work. These calls fail with the same error:
  - the start, the claim, the renewal, the steps and the end of a durable operation.
  - the schedules and their ticks, and the heartbeat.
  - the start and the end of a backup or a store check, and the end of one whose operation failed.
  - the change of the installation state.
  - the audit chain and the shipping of an audit sink.
  - the registration of the instance.
  - the count of sign-in failures.

  A refused claim leaves the operation unclaimed, so an instance of a new binary takes it. These calls stay open, so an old instance can stop cleanly. It deletes its own row, hands back its claims and the lease of an audit sink, and appends audit entries. The revocation of a token, a session or a grant stays open too.
- **Migrations.** A migration that sets a new minimum does not run while a row below that minimum exists. The new instance fails to start with an error that names the migration, the new minimum and each row: `migration 0200_example.sql sets the minimum binary version v0.4.0 while 1 instance rows are below it: ins-4q2n7xk5b6d3m1p0a8wz (v0.3.0): stop these instances, or delete the row of an instance that no longer runs (DELETE /api/server/instances/{id}), and start again`. Stop the old instances, or delete the rows of the instances that no longer run, and start the new instance again.
- **Readiness.** An instance with a binary below the minimum answers 503 on the readiness probe. The `failed` list names the check `binary-minimum`, so a load balancer takes the instance out of the pool. The body holds no version text.
- **Restore.** A restore on a binary below the minimum fails when it starts and again in the swap. The error names both versions. The live data and the minimum stay as they were. Start the restore on an instance of the new binary.

A dev build passes every minimum check: the write check, the migration check, the readiness check and the restore check. A restore never replaces the rows, and a backup does not hold them.

## When the database does not answer

The database can stop, restart or fail over to a replica. While an instance cannot reach the database, it does these things:

- `/health/ready` answers 503. A load balancer with a health check on this route takes the instance out of its pool. When the database answers but refuses writes, for example an old primary after a failover, the `failed` list names the check `store-read-only`.
- Each API answers a request that needs the database with 503 and the header `Retry-After: 5`, not 500. The Pulumi Cloud-compatible API answers `{"code": 503, "message": "..."}`. The TFE-compatible API answers a JSON:API error. The other APIs answer their usual error body. The error code is `namespace.unavailable`.
- The instance does not restart. When the database answers again, `/health/ready` answers 200 and the instance serves requests again.

The adapters treat these failures as a database that does not answer:

- A failed connection.
- The SQLSTATE codes 08000, 08001, 08003, 08004, 08006 and 08007 (a connection exception).
- The SQLSTATE codes 57P01, 57P02 and 57P03 (the database server stops, crashes or does not accept connections yet).
- The SQLSTATE code 25006 (a read-only database, for example after a failover to a replica).
- The SQLSTATE code 57014 (the server ended a statement, for example at its statement timeout).
- A round trip to the database that takes longer than 30 seconds. The server then closes the connection. A host can stop answering and keep the connection open. The request then ends after 30 seconds, not after the TCP timeout of the host.
- The SQLSTATE code 53300 (too many connections). A session that ends frees a connection, so a new try can work.
- A SQLite database that stays busy after its busy timeout.

Other errors of the database stay errors with status 500. For example, 08P01 (protocol violation) is a bug. The codes 53200 (out of memory) and 53100 (disk full) are server faults. A new try is likely to meet them again.

### Background work during a gap

A backup, a restore, a store check and a scheduled job are background operations. An instance holds a claim on the operation that it runs. The claim lasts 30 seconds, and the instance renews it. A gap in the database has these effects:

- **A gap shorter than the claim.** The step goes on. The next renewal after the gap extends the claim.
- **A gap longer than the claim.** The instance stops the step. When the database answers again, any instance claims the operation and runs the step again.
- **The limits.** A gap does not count as a failed attempt. It does not count as a crash either, because the instance writes a heartbeat after the gap. An instance that crashes writes no heartbeat, so a crash counts. After 3 crashes the operation ends failed. A step that returns only after its claim ended, while its instance lives, has its own limit. After 20 such claims with no recorded step between them, the operation ends failed. See [A step that does not end](#a-step-that-does-not-end). A backup or a restore that failed for another reason stays failed. This holds also when the gap comes while the server stores the failure.
- **The retention sweep.** The sweep stops when the database closed the connection of its lock. The next sweep does the rest.
- **The waits.** Each instance waits longer after each failed call, with a random part. So the instances do not all call the database at the same moment after the gap.

The times of the claims come from the clock of the database. After a failover, the clock of the new primary counts. Keep the clocks of the primary and the standby less than 10 seconds apart. With a larger difference, two instances can hold the same operation for a short time.

The delivery of notifications uses the clock of each instance. A difference between the clocks of two instances can send one notification two times.

### A step that does not end

The limit of 20 covers a step that returns late, after its claim ended. It does not cover a step that never returns. The server does not stop such a step, and it does not start the operation a second time in the same process. There are two cases:

| Case | What shows it |
| --- | --- |
| The step hangs, and the instance still renews the claim. For example, a disk or an object store stopped answering. | `GET /api/dustpan/v1/backups` or `GET /api/dustpan/v1/restores` shows the backup or the restore with the state `running`, `checking` or `applying` and an old `startedAt`. The metrics and `GET /health/ready` show nothing. For another background operation, nothing shows this case. |
| The step hangs, and its claim ended. For example, the database was away at the same time. | `GET /api/dustpan/v1/worker` lists the operation with the state `running` and the seconds since the claim ended. The metric `dustpan_oldest_unclaimed_operation_age_seconds` grows. The log of the instance has the line `durable operation lease is near its end with no renewal` with the operation. `GET /health/ready` stays ready. |

In the second case, another instance can claim the operation. It hangs too while the cause stays.

To end the step, repair the cause, then restart the process. The process may not end on `SIGTERM` while the step hangs. End it with `SIGKILL` then. The next claim runs the step again. When the cause stays, that step hangs too.

### How long a CLI command retries

The Pulumi CLI and OpenTofu retry a request that gets 503. The retry has a limit. A database outage that is longer than the limit makes the running command fail. The command fails with a message that has the status 503.

The e2e suite measured these times on 2026-10-28. For each version, the time is how long the CLI sent the same write again before the command failed. The suite measured them through its own proxy. The proxy answers 503 with `Retry-After: 1` when no instance is ready. The times are measurements. They are not a guarantee, and they may differ for another version, another proxy or another load.

| CLI version | Time that it retried one write |
| --- | --- |
| Pulumi 3.200.0 | 14 s |
| Pulumi 3.250.0 | 13 s |
| Pulumi 3.272.0 | 14 s |
| OpenTofu 1.11.14 | More than 30 s. The command did not fail in an outage of 60 s. It completed 6 s after the database came back. |
| OpenTofu 1.12.7 | More than 30 s. The command did not fail in an outage of 60 s. It completed 7 s after the database came back. |
| OpenTofu 1.13.2 | More than 30 s. The command did not fail in an outage of 60 s. It completed 6 s after the database came back. |

In the same suite, an outage of 7 s to 8 s did not stop `pulumi up` or `tofu apply`. Both commands completed with exit 0.

A database failover that is longer than these times makes running CLI commands fail. A command that failed leaves the state as it was before the write:

- OpenTofu: no state version stays pending, and the workspace has no lock. The one exception is a lost answer to a lock through the TFE-compatible API. See the next section.
- Pulumi: the update that the CLI could not complete stays running until its lease ends. A new `pulumi up` then answers 409 and names `pulumi cancel`. Run `pulumi cancel`, and run the command again. It completes.

Run the same command again after the database answers. The next `pulumi preview` and `tofu plan` show no changes.

### A lost answer to an OpenTofu request

A write can commit while its answer does not get to the CLI. OpenTofu then sends the same request again. The server keeps a record of the last released lock of each workspace. The record holds the lock ID, the holder and the principal that released the lock. It also holds the time of the release and the kind of release: normal or forced. The server uses the record for 24 hours after the release.

The unit list and the unit view of the inventory API show the record in the `lastRelease` field. Use it to see why a repeated unlock got success. The TFE-compatible API does not show it.

These repeated requests succeed and change nothing:

- A `LOCK` of the HTTP backend with the same lock ID from the same holder, while the holder still has that lock.
- An `UNLOCK` of the HTTP backend with the lock ID of the record, from the holder, after a normal release.
- An unlock through the TFE-compatible API (`actions/unlock`) from the holder of the record, after a normal release.
- A force-unlock from the principal that forced the release of the record. For the HTTP backend, this is an `UNLOCK` with the lock ID of the record. For the TFE-compatible API, this is `actions/force-unlock`.

A state write of the HTTP backend that OpenTofu sends again also succeeds and changes nothing. The server compares it with the current state, not with the record, so it has no time limit. The write must have the same bytes, and come from the same holder under the same lock. The state must still be the current one. If the server cannot read the current state, because the database does not answer, the request gets 503.

A repeated request writes no audit entry, because nothing changes.

After a forced release, an unlock from the original holder gets 409. The holder and the CLI see that another principal released the lock.

Two cases stay 409:

- A state write with no lock (`-lock=false`) that OpenTofu sends again. The write names no lock, so the server cannot tell a repeat from the write of a second run. The first write is stored. Run `tofu plan` to see that the state is current.
- A lock through the TFE-compatible API (`actions/lock`) that OpenTofu sends again gets 409, because the workspace has a lock. That protocol sends no lock ID, so the server cannot tell a repeat from a second run. OpenTofu waits for the time of `-lock-timeout`, and then the command fails. The lock stays. The workspace shows the holder and the time of the lock. Make sure that no other run uses the workspace, and then run `tofu force-unlock <lock id>`.

## Database settings for a failover

After a failover, the old primary can stay up as a read-only database. A pool connection to it is open, but each write on it fails with the SQLSTATE code 25006. The server uses these settings of the `DUSTPAN_DATABASE` URL. When the URL does not name a setting, the server sets the default below:

| Setting | Default | Allowed values | What it does |
| --- | --- | --- | --- |
| `target_session_attrs` | `read-write` | `read-write`, `primary` | A new connection must reach a server that is not in recovery and whose transactions are not read-only. The server applies this check for both values: `primary` gets the same check as `read-write`. |
| `connect_timeout` | `5` | Whole seconds from 1 to 60 | The time limit to open one connection. |
| `pool_max_conn_lifetime` | `30m` | `1m` to `24h` | The pool closes a connection when it is older than this time, and opens a new one. |
| `pool_max_conn_lifetime_jitter` | `1m` | `0s` to the lifetime | A random part of the lifetime, so the instances do not open their connections again at the same time. |
| `pool_health_check_period` | `10s` | `1s` to `10m` | The pool checks the idle connections with this period and replaces a connection that is closed. |

The server also sets TCP keepalive on each connection: 15 seconds idle, 5 seconds between probes, and 3 probes.

A duration is a number with a unit, for example `5m` or `30s`. A value outside the allowed values stops the start of the server with the error code `store.failover-setting-invalid`. The error names the setting and the allowed values. The server does not change a value to make it valid. A setting that appears two times in the URL also stops the start. The variables `PGTARGETSESSIONATTRS` and `PGCONNECT_TIMEOUT` of the environment do not apply: the URL or the default decides.

At the start, the server writes the effective value of each setting to its log, with the word `url` or `default` for where the value came from. The log also gives the 30-second limit of each round trip.

Example:

```
DUSTPAN_DATABASE='postgres://dustpan:<password>@db.example.com:5432/dustpan?sslmode=verify-full&pool_max_conn_lifetime=10m'
```

The defaults are values that the project chose. Nobody measured them against a managed database.

The server also does these things to leave a read-only server:

- **A write that fails with 25006.** The connection reached a server that refuses writes. So the server closes all connections of the pool. A connection in use closes when its request ends. New connections must pass the check of `target_session_attrs`. The server closes the pool at most one time in 5 seconds. Each time, it writes a warning to its log with the reason `read-only`.
- **A 25006 in a read-only transaction of the server.** This can be a defect of the server, not a read-only database. So the server first checks its idle connections. It closes the pool only when one of them reaches a server that refuses writes.
- **The readiness probe.** The check of the store reads whether the database accepts writes, in one statement. When the database refuses writes, the probe answers 503 with the check `store-read-only`. The server then closes the connections of the pool in the same way. When the check cannot run, the probe answers 503 with the check `store`.

The server also sets the TCP keepalive of each connection. It sends a keepalive after 15 seconds without traffic, then every 5 seconds. After 3 keepalives with no answer, the connection closes. So an idle connection to a host that stopped answering closes in about 30 seconds.

### Server timeouts

The server sets these values on each connection to the database:

| Setting of the database session | Value | What it does |
| --- | --- | --- |
| `statement_timeout` | 25 seconds | The database ends a statement that runs for longer. The request gets 503 with `Retry-After: 5`, and the log names the cause. The connection stays in the pool. |
| `idle_in_transaction_session_timeout` | 60 seconds | The database ends a session that stays in a transaction with no statement for longer, and frees its locks. |
| `client_connection_check_interval` | 5 seconds | The database checks that the client is still there while a statement runs, and stops the statement of a client that went away. |

The URL cannot change these values. They act before the 30-second limit of each round trip. So a slow statement on a database that answers ends on the database, and its locks go free.

Some work runs for longer than these values. It has its own limit for each statement, and for the time in a transaction with no statement:

| Work | Statement limit | Limit with no statement |
| --- | --- | --- |
| A backup, a restore, and the copy of the rows of a backup | 1 hour | 15 minutes |
| The migrations at the start | 15 minutes | 15 minutes |
| The creation and the removal of a staging schema | 10 minutes | 1 minute |

This work sets its limits for its own transaction only. The work then gives its connection back to the pool. The server resets the session of that connection (`RESET ALL`). So the next request gets the values of the table above. The reset has a limit of 2 seconds. When the reset fails, the server closes the connection.

A write keeps its namespace for at most 20 seconds. PostgreSQL counts the time from the moment that the write holds the namespace, not from its wait. At the limit, PostgreSQL ends the transaction and its connection. Nothing of the write is stored. The request gets 503 with `Retry-After: 5`, and the log names the operation. No setting makes this limit longer. With synchronous replication, the limit does not include the wait of a commit for the standby. A standby that does not answer can hold up a namespace for longer. The work of the table above has its own limits. A SQLite database has no such limit. It has one writer at a time.

The writes of one namespace share a queue. Some writes need the namespace alone, for example a claim renewal or a job write. They wait for the writes before them, and later writes wait behind them. So one slow write also holds up the later state saves of its namespace. Other namespaces do not wait.

The lease of an apply claim is 90 seconds, and the wrapper renews it each 30 seconds. When the database stops for about 60 seconds, a renewal can come too late, and the lease can end. The same can happen when a renewal waits for an installation that enters maintenance mode.

When a connection breaks, the driver closes it in the background. It first sends a cancel request on a new connection, which `connect_timeout` limits. A request can meet the 30-second limit. Its connection can then keep its slot of the pool for up to 15 seconds longer, while the driver closes the connection.

### What was tested

The tests ran on 2026-11-01 against PostgreSQL 18.6 on one host, with pgx 5.11.0 as the driver:

- Each setting above gets its default when the URL does not name it. It gets the value of the URL when the value is inside its range. A value outside its range stops the start, and the error holds no part of the URL besides the value.
- The server answers 503 with `Retry-After: 5` and the error code `namespace.unavailable` for each write while a proxy cuts all its database connections. After the proxy lets the connections through again, the same server accepts writes. Nobody restarted it.
- A session that the database ended (`pg_terminate_backend`) gives the same 503 answer.
- When the database turns read-only (`default_transaction_read_only = on`) and its sessions end, the server does not open a new read-only session. Reads and writes then answer 503 until the database accepts writes.
- With the default settings, the server does not open against a read-only database. It opens against the same database when the database accepts writes.
- A proxy held all bytes of a connection and closed nothing. Each kind of round trip then ended with 503 within the 30-second limit. The kinds are a statement, a read of rows, a batch, a copy, a savepoint, a commit and a rollback. The test used a shorter limit to run fast.
- A statement that runs for longer than the statement timeout of the database answers 503, and the next statement on the same connection works.
- Work with its own limits gets them inside its transaction. The next request on the same connection gets the values of the server again. A value that the work set for its session does not stay.
- The reset of a connection to a host that stopped answering ended in about 2 seconds, and the pool had a free slot again.
- A pool whose sessions are read-only closes its connections after one write fails with 25006. This is also true for a pool of one connection that the failed request still holds. A burst of such failures closes it only one time. A write in a read-only transaction of the server does not close a pool of writable connections.

### What should work, and was not tested

No test ran on these systems:

- A managed database service.
- A real promotion of a standby.
- A proxy that pools connections.
- A URL with more than one host.

The notes below follow from how the services are documented to work. They are not results. Read the documentation of your service for the failover time, and test a failover before you rely on it.

A URL can name more than one host, separated by commas. With `target_session_attrs=read-write`, the driver should try the hosts in order and use the first one that accepts writes. This is how the driver documents it. Nobody tested it here. Use this form only when the database service does not give one address that always names the primary.

| Service | Address to use | What the vendor page says | Vendor page |
| --- | --- | --- | --- |
| Amazon RDS Multi-AZ | The endpoint name of the DB instance | The failover changes the DNS record of the DB instance to point to the standby. You must open the existing connections again. | [Failover process for Multi-AZ DB instances](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/Concepts.MultiAZ.Failover.html) |
| Google Cloud SQL, high availability | The IP address or the connection string of the instance | The standby shares the static IP address of the primary. The failover closes the existing connections. | [High availability](https://docs.cloud.google.com/sql/docs/postgres/high-availability) |
| Azure Database for PostgreSQL flexible server, zone-redundant high availability | The server host name | Clients connect to the host name of the primary server. The failover updates the DNS record of that name to the IP address of the standby. | [High availability](https://learn.microsoft.com/en-us/azure/postgresql/high-availability/concepts-high-availability) |
| Patroni | The address of a proxy or a load balancer that sends traffic only to the leader. Use `GET /primary` of the Patroni REST API as its health check. | `GET /primary` answers 200 only on the node that runs as the primary with the leader lock. The page does not say what happens to open connections. | [REST API](https://patroni.readthedocs.io/en/latest/rest_api.html) |
| CloudNativePG | The `rw` service of the cluster. Its name is `<cluster name>-rw`. | The `rw` service points to the primary instance. The `ro` service points to the replicas. The `r` service points to any instance of the cluster, the primary included. Use `rw`. Not checked against the vendor page on the documentation site: the check read the source file of the documentation in the project repository. | [Service management (source file)](https://github.com/cloudnative-pg/cloudnative-pg/blob/main/docs/src/service_management.md) |

The "What the vendor page says" column is a summary of the page on 2026-10-30. It is not a test result. Do not use the address of one node or a read-only service.

For each service, keep the default `target_session_attrs=read-write`. A server that is not the primary then cannot hold a connection of the pool.

During the failover, the instances answer 503 on the readiness probe. They also answer 503 on each request that needs the database. Section "When the database does not answer" describes this. This guide makes no claim about the failover time or about data loss. Both depend on the service and on its settings for synchronous replication.

## Settings that stay on one host

Some targets write to the disk of the host that runs the instance. Each instance then holds a part of the data.

- A `dir:` backup target. Each instance writes its backups to its own disk. A restore on another instance does not find them. Use an S3-compatible backup target.
- A `file:` audit sink. One `worker` process at a time ships a sink, and it writes the entries of all instances to its own disk. When another process takes the sink, the next entries go to the disk of that host. The entries are then in several files, and one entry can be in two files. The server does not write the entries of a lost disk again. Use a `blob:`, `syslog+tls://` or `webhook:` sink.
- A `file:` log sink. Each instance writes only its own log lines. Collect the files from each host, or use a `syslog+tls://` sink.

## Behind a load balancer

Set `--public-url` to the URL that clients use, for example `https://dustpan.example`. Without it, each instance makes absolute URLs from the host of each request. Console sign-in needs the public URL.

Set `--trusted-proxies` (`DUSTPAN_TRUSTED_PROXIES`) to the addresses of the load balancer. The server then reads the client address from the forwarding header in `--trusted-proxy-header`. Without it, the audit log and the IP allowlists see the address of the load balancer.

Set the proxy timeouts to more than the drain timeout and the shutdown wait: at least 50 seconds. A shorter idle timeout or response timeout can cut a request in flight before the instance answers it.

Send health checks to the readiness probe. The [observe guide](observe.md) gives the probe paths.

A page cursor of a state read is valid only on the instance that made it. Another instance answers 400. Use session affinity, or read again from the first page.

## Limits that count in each instance

These limits count in the memory of one instance. The limit of the installation is the limit of one instance times the number of instances.

| Limit | What it bounds | Effect with several instances |
| --- | --- | --- |
| `--max-body-bytes-in-flight` | The memory that large request bodies hold at one time. | Each instance keeps its own budget. This is the intended effect: the limit protects the memory of one process. |
| Audit entries of refused requests | One audit entry for each refused action, object kind and scope in each minute, with a count of the others. | Each instance writes its own first entry for a key in a minute. The entries of the same denial can be as many as the instances. |
| Checks of a Git host connection, and calls that the key of the app signs | One check of a connection in 10 seconds. 30 checks of an installation of the Git host in 1 minute. 80 signed calls of the app in 1 minute, for all its installations. | Each instance applies the limits. The checks that the Git host receives can be as many as the instances times the limit. The sum of the signed calls of the app can pass the GitHub limit of 5,000 in an hour. |
| Memory of password hashes, `--password-hash-memory-budget-kib` | The memory that password hashes use at one time. | Each instance keeps its own budget. This is the intended effect: the limit protects the memory of one process. |
| Requests that wait after too many failed sign-ins | 4 waiting requests at one time for each source address (the /64 for IPv6) and each kind of sign-in. A passkey sign-in does not wait here. | Each instance counts its own waiting requests. The failures of all instances count in the database. An instance applies a spent budget after the next failed sign-in that it gets from that address. When an instance cannot write the count, only its own budget applies. |
| Passkey sign-in: the starts, the places for the checks and the used challenges | See [Limits of the sign-in](../reference/settings-api.md#limits-of-the-sign-in). | Each instance has its own counts. A challenge gives one try for each instance. A response that passed works once for all instances. The failures of all instances count in the database. |
| Start of a passkey registration | 10 in 5 minutes for each person. | Each instance counts the requests that it gets. |
| Exchange of a client certificate | 30 in 1 minute for each client address, and 600 in 1 minute for all addresses. Refused requests count too. | Each instance counts the requests that it gets. |
| Requests of runners | 10 polls in 1 second for each runner, and 50 calls in 1 second for each job session of a launcher. One open poll for each runner. | Each instance counts the requests that it gets. A phase still goes to one runner only, because the claim is in the database. |
| Open log streams of jobs | 8 for each principal, and 256 for all principals. | Each instance counts its own streams. |
| Plugin and provider downloads that use a temporary file, `--max-plugin-spools` and `--max-plugin-spools-per-principal` | By default, 8 at one time in total, and 2 plugin downloads for each principal. A provider download counts against the total only. | Each instance counts its own downloads. This is the intended effect: the limit protects the disk of one host. |
| Denied reads of outputs with a job token | One denied read in 1 minute gets the full answer. The next ones answer 429. | Each instance counts the denials that it gets. |
| `--blob-cache-bytes` | The memory of the blob cache. | Each instance keeps its own cache. |

These limits count in the database, so they hold for all instances:

- The sign-in failure budget, as the table says.
- The lockouts by user name.
- The limits of open jobs of a stack or workspace, and of a namespace.
- The limit of pending state versions of a workspace.
- The limits of the test of a notification destination.

## Limits

- SQLite holds one instance only. Do not start two processes on one SQLite file.
