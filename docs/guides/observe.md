# Observe the server

This guide shows how to check liveness and readiness, scrape metrics, and read request logs.
The end-to-end suite covers the metrics route and both probes.

## Liveness and readiness

`GET /health/live` is liveness.
It checks nothing and answers 204 with no body.
It needs no sign-in.
`GET /health/ready` is readiness.
It runs the checks of each component that the process runs (`api` and `worker`).
Each ping gets 2 seconds.
It answers 200 when each check succeeds:

```json
{"status":"ok","components":[{"name":"api","status":"ok","info":{"audit-chain":"admits"}},{"name":"worker","status":"ok"}]}
```

The field `components` lists each component with its `status`.
The `info` of the `api` component shows the state of the audit chain gate: `admits`, or `waiting` while a change of the chain waits for approval.
The `info` never makes the probe answer 503.
`GET /health/ready/{component}` answers for one component, and answers 404 for a component that the process does not run.
It answers 503 with `"status":"unavailable"` and the names of the failed checks, and no error text:

```json
{"status":"unavailable","components":[...],"failed":["store"]}
```

The field `failed` holds each failed check once, and each component also lists its own failed checks.
The names are:

| Check | Meaning |
| --- | --- |
| `store` | The store does not answer. |
| `store-read-only` | The database refuses writes, for example an old primary after a failover. |
| `blob` | The blob store does not answer. The `api` component runs this check. |
| `binary-minimum` | The binary is older than the minimum version of the schema. |
| `sink-lag` | The oldest audit entry that waits for a sink is more than 300 seconds old, or the API cannot read the cursor of a sink. The API holds this check for 30 seconds after the sinks caught up. Check the sink destination and the worker logs. |
| `chain-gate` | The API cannot read the stored audit chain state in time, or reads a state other than `on` or `off`. Or the `--audit-chain` setting differs from the stored state, and no change waits for approval. The log entry `audit chain readiness check failed` names the reason, the setting and the stored state. `opendustpan audit-chain status --server https://dustpan.example` shows the stored state. |
| `claim-loop` | The claim loop of the `worker` component did not run in the last 2 claim intervals. |
| `draining` | The process stops. The body then holds `status` and `failed` only, and the header `Retry-After` names the drain time. |

The server log has the reason.
It has one entry `readiness check failed` when a check starts to fail or fails for a different reason, and one entry `readiness check passed` when the check passes again.
Each entry names the `check` and the `component`. The entry of a failure also has the `reason` and the `error`.
The reason is, for example, `connection failed` or `no answer in time`.
The log gets at most one entry in 10 seconds for each check of a component. A change that stays gets its entry from the first probe after that time.
A caller that stops before the server answers writes no entry. The server checks one component after the other, for at most 2 seconds each. So give the probe a time limit of more than 4 seconds with both components, and of more than 2 seconds with one.
An error text that looks like it has a credential is hidden.
The checks `chain-gate` and `claim-loop` do not write these entries.

The body has media type `application/json`.
Both probes stay public and need no sign-in.
Both log at `debug`.

## Health command and the container image

`opendustpan health` probes `GET /health/ready` on the local server.
It prints `ready` and exits 0 on a 2xx answer.
It exits 1 on each other result.
It reads `--listen` (`DUSTPAN_LISTEN`) and `--tls-cert` (`DUSTPAN_TLS_CERT`).
With `--tls-cert` set, it probes over HTTPS.

```sh
opendustpan health --listen :8080
```

The image defines a `HEALTHCHECK` that runs this command every 30 seconds.
Read the status with `docker inspect --format '{{.State.Health.Status}}' dustpan`.
Kubernetes ignores `HEALTHCHECK` and uses its own probes.

## Metrics endpoint

`GET /api/server/metrics` writes the registry in the Prometheus text format.
It needs `Authorization: Bearer <token>`.
It declares the action `server:observe` on the object `@server`.
An administrator holds the action.
A request without a token answers 401. A valid token without `server:observe` gets 403.
The media type is `text/plain; version=0.0.4`.

```sh
printf 'Authorization: Bearer %s\n' "$DUSTPAN_ADMIN_TOKEN" | curl -H @- https://dustpan.example/api/server/metrics
```

Scrape it with a Prometheus job that uses the `authorization` setting.

```yaml
scrape_configs:
  - job_name: dustpan
    metrics_path: /api/server/metrics
    authorization:
      credentials: <admin token>
    static_configs:
      - targets: ['dustpan.example:8080']
```

The static admin token holds every right until a later change, so the scrape job holds that token.
The server has no second listener.
Serve metrics on a private port through a proxy rule for now.

## Metric families

| Family | Labels |
| --- | --- |
| `dustpan_http_requests_total` | `adapter`, `route`, `method`, `code` |
| `dustpan_http_request_duration_seconds` | `adapter`, `route`, `method` |
| `dustpan_http_requests_in_flight` | `adapter` |
| `dustpan_build_info` | `version` |
| `dustpan_process_start_time_seconds` | (none) |
| `dustpan_go_goroutines` | (none) |
| `dustpan_go_heap_bytes` | (none) |
| `dustpan_go_gc_cycles_total` | (none) |
| `dustpan_readiness_failures_total` | (none) |
| `dustpan_audit_append_failures_total` | (none) |
| `dustpan_audit_sink_entries_total` | `sink` |
| `dustpan_audit_sink_failures_total` | `sink`, `reason` |
| `dustpan_audit_sink_skipped_total` | `sink` |
| `dustpan_audit_sink_lag_seconds` | `sink` |
| `dustpan_audit_sink_lag_entries` | `sink` |
| `dustpan_audit_chain_invalid` | (none) |
| `dustpan_audit_chain_check_errors_total` | (none) |
| `dustpan_audit_chain_read_errors_total` | (none) |
| `dustpan_audit_restore_check_failures_total` | (none) |
| `dustpan_log_sink_dropped_total` | `sink` |
| `dustpan_git_host_connection_refused_total` | `reason` |
| `dustpan_worker_silent_seconds` | (none) |
| `dustpan_oldest_unclaimed_operation_age_seconds` | (none) |
| `dustpan_runner_poll_skipped_jobs_total` | (none) |
| `dustpan_job_claim_poll_skipped_total` | (none) |
| `dustpan_config_reloads_total` | `result` |
| `dustpan_config_last_reload_success` | (none) |
| `dustpan_inactivity_sweeps_total` | `result` |
| `dustpan_deleted_unit_sweep_total` | `result` |
| `dustpan_signin_failure_counter_errors_total` | `operation` |
| `dustpan_signin_exchange_limit_total` | `result` |
| `dustpan_name_locks` | (none) |
| `dustpan_name_locks_read_errors_total` | (none) |
| `dustpan_blob_purge_pending` | (none) |
| `dustpan_blob_purge_oldest_age_seconds` | (none) |
| `dustpan_blob_purge_read_errors_total` | (none) |
| `dustpan_backup_last_success_timestamp_seconds` | (none) |
| `dustpan_backup_failures_total` | `cause` |
| `dustpan_backup_read_errors_total` | (none) |
| `dustpan_blob_deletes_waiting_total` | `reason` |
| `dustpan_registry_sweep_deleted_total` | `kind` |
| `dustpan_registry_sweep_last_run_time_seconds` | (none) |
| `dustpan_mtls_exchange_refused_total` | `reason` |

The route label holds the registered pattern, never the path.
A request that matches no pattern uses `unmatched`.
The adapter label is `pulumi`, `opentofu`, `inventory` or `server`.
No label holds a namespace, a user, a token or a unit name.
The duration family also writes `_bucket`, `_sum` and `_count` series.
`dustpan_build_info` holds 1 with the server version.
`dustpan_process_start_time_seconds` holds the start time in seconds.
`dustpan_audit_append_failures_total` counts audit entries lost because the
append failed.
Alert when it is above zero. The audit guide shows the rule.
We designed this alert against NIST SP 800-53 AU-5 and PCI DSS v4.0.1
requirement 10.7, which ask for an alert when audit logging fails. This is not
a compliance claim.
`dustpan_audit_sink_failures_total` counts the failed deliveries of an audit
sink, with the labels `sink` (the sink name) and `reason` (`size` for an
entry the sink refused because it cannot hold it, `unreachable` when the
sink never reached its receiver, `write` for any other failed write, `read`
for a failed entry, cursor or namespace read, and `lease` for a failed sink
lease take).
A refused entry logs one error line per entry with the sink name, its scope
and its sequence.
Any other failure logs one error line per round with the sink name, the
reason, and the sequence of the first entry of the failed batch when the
round knows it.
A round that never read a batch, for example a failed lease take or a failed
entry, cursor or namespace read, carries no sequence.
We designed this alert against NIST SP 800-53 AU-5 and PCI DSS v4.0.1
requirement 10.7. The audit log in the database keeps every entry, and the sink
is its live copy.
`dustpan_audit_sink_lag_entries` holds the count of entries a sink has not
delivered yet, or 0 when the sink is up to date.
The server sets both lag gauges to 0 when it starts, and sets the measured
value after each delivery round of the sink. A process that does not ship the
sink measures it at the same interval. The value is for the whole installation,
so take the maximum over several processes, not the sum.
A sink with undelivered entries can show 0 until its first round ends.
A sink has no series in `dustpan_audit_sink_entries_total` until it accepts its
first entry.
Alert when it keeps growing: the sink falls behind.
The audit guide shows the rules.

```yaml
groups:
  - name: dustpan
    rules:
      - alert: DustpanAuditSinkRefusedEntry
        expr: increase(dustpan_audit_sink_failures_total{reason="size"}[15m]) > 0
        labels:
          severity: critical
        annotations:
          summary: An OpenDustpan audit sink refused an entry it cannot hold
      - alert: DustpanAuditSinkLagging
        expr: max by (sink) (dustpan_audit_sink_lag_entries) > 50
        labels:
          severity: warning
        annotations:
          summary: An OpenDustpan audit sink falls behind
```
`dustpan_signin_failure_counter_errors_total` counts the failed calls of
the failure budget that all server processes share, with the label `operation`
(`add` or `prune`).
While these calls fail, each server process keeps only its own budget.
`dustpan_signin_exchange_limit_total` counts the sign-ins that found all 64 places
for a token request to their identity provider in use on this server. The label
`result` is `waited` for each of them, and `refused` too for one that got no place
in 3 seconds. A growing `refused` means that the provider is slow, or that someone
sends many callbacks.
`dustpan_config_reloads_total` counts the reloads of the configuration file
with the label `result` (`success` or `failure`).
`dustpan_config_last_reload_success` holds 1 when the last reload succeeded,
and 0 when it failed. It holds 1 at start. Alert when it holds 0: the server
kept its old configuration, and the log line `config file reload failed`
names the key and the rule.
`dustpan_inactivity_sweeps_total` counts the runs of the inactivity disable.
The `result` label is `success` or `failure`.
Alert when the `failure` series grows: a failed run disables nothing.
`dustpan_deleted_unit_sweep_total` counts the outcomes of the retention
expiry. The `result` label is `purged`, `skipped`, `finished` or
`failed`. `finished` counts the blob purge records that the run finished.
`failed` counts the failed purges, blob deletes and record finishes, and the
runs that could not read the store.
Alert when the `failed` series grows: a failed purge keeps the unit until the
next run. The log line of each failure names the unit and the error kind.

`dustpan_blob_purge_pending` holds the number of purged units whose blobs are
not deleted yet. Each such unit has a blob purge record until the retention
sweep finishes it.
`dustpan_blob_purge_oldest_age_seconds` holds the age in seconds of the oldest
of these records, or 0 when none exists.
Both gauges count every namespace. They have no label.
The sweep deletes the blobs of a record only after a grace period of 24 hours.
So an age of up to one day is normal. An age that keeps growing past one day
shows that the sweep does not finish the records.
Each scrape reads the store. Both gauges share one read. The read stays valid
for 2 seconds after it completes, so a slow read still supplies both gauges.
A failed read exports 0 for both gauges. The worker gauges behave the same way.
`dustpan_blob_purge_read_errors_total` counts the failed reads of the two blob
purge gauges, so an alert on it shows a store outage that the two gauges hide.

`dustpan_blob_deletes_waiting_total` counts the blob deletes that did not run
because the take of their lease was refused, with the label `reason`.
`backup` counts a delete that waits for a running backup.
`restore` counts a delete that waits for a running restore.
`no-guard` counts a delete of a deleter that has no guard.
`guard-error` counts a delete that a failed take or an unknown answer kept
back.
A take that stops because its caller was canceled, for example at shutdown,
counts nothing.
A counter that rises for a long time while no backup or restore runs means
the deletes do not drain.

`dustpan_registry_sweep_deleted_total` counts the files that the registry sweep
deleted, with the label `kind`. `staged` counts the uploaded files that no
publish used. `content` counts the stored files that no release names.
`dustpan_registry_sweep_last_run_time_seconds` is the time of the last run that
this instance completed, in Unix seconds. It has the value 0 on an instance that
completed no run. One instance runs the sweep each hour, so read the maximum of
all instances. A maximum that is more than 2 hours old means that the sweep does
not run, or that each run fails, is held or is skipped. A run that reaches
its time limit saves its place and updates the time. The page [Write attempts](../reference/write-attempts.md#the-sweeps)
gives the rules of the sweep.

The audit chain families are explained in the audit log guide.
`dustpan_git_host_connection_refused_total` counts the connections to a Git
host that the server refused to open. The `reason` label is
`installation-not-assigned`, `address-changed`, `no-registration`,
`key-not-opened`, `address-refused` or `other`.
`dustpan_worker_silent_seconds` holds the seconds since a worker last claimed
or renewed a claim, on the clock of the store.
`dustpan_oldest_unclaimed_operation_age_seconds` holds the seconds that the
oldest unclaimed durable operation or due schedule waits, or 0 when none
waits. Alert when either gauge keeps growing: no worker takes the work.
`dustpan_runner_poll_skipped_jobs_total` starts at zero on each server.
Each runner poll counts matching jobs beyond the first 64 before it takes
work. For example, 70 matching jobs add 6, even if the runner takes the
first job. The next poll can count the same waiting jobs again. The count
uses the pool, runner labels, assignment version and claim expiry.
A long poll can try more than once.
Each poll counts at most 1,024 matching jobs, so one poll adds at most
960. When more than 1,024 jobs match, the counter is a lower bound: a
queue of 5,000 matching jobs also adds 960.

`dustpan_job_claim_poll_skipped_total` starts at zero on each server.
When a job poll skips 64 operations and returns no work, the counter rises
by 64. It counts the operations the poll examined and skipped. It does
not measure queue length. If the count keeps growing, look for
`the claim skipped an operation` in the server log and check the job IDs.

## Monitor name lock rows

A failed sign-in can add rows to `name_locks` faster than the hourly prune
deletes them. The gauge `dustpan_name_locks` counts rows across all scopes.
It includes names that have no active lock. A store that cannot count rows
omits both metrics.

The server keeps each result for 2 seconds. If the read fails or takes more
than 5 seconds, the gauge shows 0 and `dustpan_name_locks_read_errors_total`
increases by 1. In this case the count is unknown. Check `GET /health/ready`.

Read the gauge for a week. In the Prometheus rule below, replace `1000000`
with a threshold above the highest normal count for your installation.

```yaml
groups:
  - name: dustpan-name-locks
    rules:
      - alert: DustpanNameLocksGrowing
        expr: dustpan_name_locks > 1000000
        for: 30m
      - alert: DustpanNameLocksReadFailing
        expr: increase(dustpan_name_locks_read_errors_total[1h]) > 0
```

## Alerts for backups

A server with a backup target has these metrics.

`dustpan_backup_last_success_timestamp_seconds` holds the Unix time of the end of the last good backup.
Each instance reads the stored backups on the first scrape after a restart and keeps the result for 2 seconds.
Two instances can briefly show different times.
It is 0 when no good backup exists or when the read fails.
A backup that a restore started does not count, because it does not show that your schedule works.
`dustpan_backup_read_errors_total` counts the failed reads.

`dustpan_backup_failures_total` counts the failed backups with the label `cause`.
The list of causes is in the [backup guide](backup-restore-upgrade.md#find-out-why-a-backup-failed).
The process that ends the backup counts it.
A process that stops at that moment can lose one count. The audit entry of the failed backup is not lost then.

Use both rules. A failed backup raises the counter. A schedule that does not run raises nothing, and only the first rule finds it.
The value 93600 is 26 hours, for one backup each day. Change it to fit your schedule.

```yaml
groups:
  - name: dustpan-backups
    rules:
      - alert: DustpanNoGoodBackup
        expr: >-
          time() - max(dustpan_backup_last_success_timestamp_seconds) > 93600
          or absent(dustpan_backup_last_success_timestamp_seconds)
        for: 15m
        labels:
          severity: critical
        annotations:
          summary: OpenDustpan has no good backup of the last 26 hours
      - alert: DustpanBackupFailed
        expr: sum by (cause) (increase(dustpan_backup_failures_total[1h])) > 0
        labels:
          severity: warning
        annotations:
          summary: An OpenDustpan backup failed
```

The first rule fires on a new installation until its first good backup.
It also fires on a server with no backup target.
The gauge does not check that the files are still in the target. `opendustpan backup check` does that.

## Request log

One middleware writes one line for each request.
Each line holds `method`, `route`, `status`, `duration_ms`, `bytes`, `request_id`, `adapter`, `client_ip` when the server knows the address and, for a signed-in request, `subject`.
The route is the pattern only, never the path.
Probe and metrics requests log at `debug`.
`--log-level` (`DUSTPAN_LOG_LEVEL`) sets the level.
The default is `info`.
Values are `debug`, `info`, `warn` and `error`.
`--log-format` (`DUSTPAN_LOG_FORMAT`) sets the format.
The default is `json`.
Values are `json` and `text`.
The server escapes each control character in a log value as visible text, for example `\n` for a line feed.
Thus a value cannot start a new log line.
The server also escapes invisible format characters, for example U+200D, as `\u` escapes, such as `\u200d`.

### Find a refusal of the runner API

Each answer has a request ID in the header `X-Request-Id`.
When the runner API refuses a request, the server writes the line `runner request refused` with this ID as `request_id`.
The line also holds the `status` and the `code` of the answer.
It can hold `error`, when the answer does not give the full reason.
A value that the client sent in quotes shows as `[removed]`.
A refusal before the server verifies the key or the token of the caller logs at `debug`, with no `error`.
Examples are a release that the server does not accept and a proof that is not valid.
Thus a caller with no credentials cannot fill the log.
To find a runner that the server refuses for its release or its join token, look in the audit log.
The actions `runner.request.refused` and `runner.join.refused` give the reason.
`--log-level debug` also shows the line with the request ID.
An answer with a status of 500 or more has the line `runner request failed`.

### Find who fills the memory of large requests

Many answers of `503` on the state and update routes can mean that a few accounts hold the memory budget of large request bodies.
Two accounts that send slowly together can hold it for up to 5 minutes at a time.
[Large request bodies](../reference/code-rules.md#large-request-bodies) gives the limits.

1. In the request log, look for requests with a `duration_ms` of more than 60000 on the routes that answer `503` to others.
   The server writes the line of a request at its end, so a request that still runs has no line yet.
2. Read `subject` and `client_ip` of these lines.
   A request with the token of an update or with an upload URL has no `subject`.
   Then compare its `client_ip` with the lines that have a `subject`.
3. If the requests are not honest, [disable the principal](principals-and-groups.md#disable-and-enable).
   It then cannot sign in or use its tokens.
   A request that already runs can continue until its limit of 5 minutes.

## Send the application log to other targets

The server writes its log to stderr by default.
`--log-sink` (`DUSTPAN_LOG_SINK`) sends it to other targets instead.
Give `--log-sink` once for each target.
In `DUSTPAN_LOG_SINK` and in the key `log-sink` of the configuration file, separate the targets with spaces or line breaks.
The start log shows only whether `log-sink` is set, because a webhook URL can hold a token.
Each target is `[<name>=]<target>`:

| Target | Example |
| --- | --- |
| Standard error, in the format of `--log-format` | `stderr` |
| Standard output, in the format of `--log-format` | `stdout` |
| A file of JSON lines | `file:/var/log/dustpan/server.jsonl` |
| Syslog (RFC 5424) over UDP, TCP or TLS | `syslog+tls://logs.example:6514` |
| A signed HTTPS webhook | `webhook:https://logs.example/hooks/dustpan` |
| OTLP logs over HTTPS | `otlp:https://collector.example:4318` |

```sh
opendustpan serve --log-sink stderr --log-sink 'syslog+tls://logs.example:6514'
```

Name `stderr` too when you want to keep the stderr lines.
A syslog target uses the facility `local0` (16) unless you set `?facility=<0 to 23>`.
`?max-size=<bytes>` caps a message: from 480 to 65507 bytes over UDP, and from 480 to 65536 bytes over TCP and TLS.
The default is 8192 over UDP and 65536 over TCP and TLS.
Raise the matching limit of the receiver to at least the same size.
With rsyslog set `$MaxMessageSize`. On a TCP input also set `MaxFrameSize`.
The defaults of both may be below 64 KiB. Check the receiver's limit.
With syslog-ng set `log-msg-size()`. Its default may be below 64 KiB. Check the receiver's limit.
The sink never shortens a field and never sends a changed entry.
The sink refuses a line above the cap and never sends it.
A refused line is skipped and counted in `dustpan_log_sink_dropped_total`.
The audit log guide states the full guarantee for audit entries.
A webhook target signs each request with the key in `DUSTPAN_LOG_WEBHOOK_SECRET`, or in a file that `DUSTPAN_LOG_WEBHOOK_SECRET_FILE` names.
An OTLP target sends the lines to `<URL>/v1/logs` as OTLP/HTTP with the JSON encoding.
Set the headers of the target, for example an API key, in `DUSTPAN_LOG_OTLP_HEADERS`, or in a file that `DUSTPAN_LOG_OTLP_HEADERS_FILE` names.
The audit log guide describes the record format, the syslog format, the webhook signature and the OTLP format.
Object storage is a target of the audit log only.

A target other than a stream is best effort.
The server puts each line in a queue of 4,096 lines and never waits for the target.
It writes the queue in batches, at least once a second.
When the queue is full or a write fails, the server drops the lines.
`dustpan_log_sink_dropped_total{sink="<name>"}` counts them.
Without a name, the kind is the name: `file`, `syslog`, `webhook` or `otlp`.
The server opens a file target again on `SIGHUP`, as it does for the audit log.

## Request IDs

The server mints a new request ID for each request.
It returns the ID in `X-Request-Id`.
It ignores an ID that the client sends.

## What the server never logs

The server never writes these values to a log, a metric or an error response:

- A credential header or a token.
- A request path or query.
- A request or response body.
- State, checkpoint or secret content.
- A key or the database URL.
- Driver error text.

A test sends canary values through both tool adapters and fails when one appears in the log or in the metrics output.

## What this guide does not cover

These items are not in this release.

- Rate limits.
- Tracing.
- A second listener.
