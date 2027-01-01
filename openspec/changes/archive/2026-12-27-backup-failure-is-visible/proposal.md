# Show a failed backup, and say why a restore stopped

Issue: #6461.

## Why

**Persona: operator.** An operator runs a backup each night and restores when something is lost. A deleted workspace once made each backup fail, and each restore too. The operator saw little of it:

1. **API and CLI.** `GET /api/dustpan/v1/backups` showed `state` `failed`. A restore that stopped at its own backup of the live data showed only `restore failed`. The text did not name the step or the cause, or say that the live data did not change. The one command that helps is `opendustpan backup`: it repeats the step alone.
2. **Log.** The line of a failed backup held only an error class.
3. **Metrics.** No metric showed a failed backup, or that no backup ran.
4. **Audit log.** A failed backup wrote no entry.
5. **Docs page.** `docs/guides/observe.md` had no alert rule for backups.
6. **Console.** It reads the list of the backups. That is work in `OpenDustpan/console`.

## What changes

- Each failed backup has one cause from a fixed list. The row, the log line, the counter and the audit entry use it.
- The error text names the step and the object: the namespace, the workspace, and if a person deleted it. For any other object it gives the blob key and the read that failed. It holds no driver text.
- `dustpan_backup_last_success_timestamp_seconds`, `dustpan_backup_failures_total` and `dustpan_backup_read_errors_total` are new. The guide has two alert rules.
- One audit entry for each failed backup, in the transaction that ends the row.
- A restore that stops at its backup of the live data has the code `restore.pre-backup-failed`. It says so, gives the cause of that backup, and says that the live data did not change.

## Out of scope

- A new field for the last backup. `GET /api/dustpan/v1/backups` lists the newest backup first, with `state`, `endedAt` and `error`, so the console reads the first item.
- An alert rule in the Helm chart. The chart has a ServiceMonitor and no alert rules.
- A notification by email or chat.

## ADR check

- **ADR 30 decision 9** (changed by ADR 210 for the paths): "lists the backups that this installation made, newest first". Not owner-tagged. The change adds no field and no route.
- **ADR 32 decision 5** (changed by ADR 34, 60 and 210, none for this rule): "No label holds a namespace, a user, a token or a unit name." Not owner-tagged. The only label is `cause`, with a fixed list. The decision also says that "Store and blob counters, and lock and lease gauges, wait for a later ADR". The new families count backups. They are none of these.
- **ADR 32 decision 7 and ADR 60 decision 16**: no "driver error text" in a log, a metric, an error response or a sink. Not owner-tagged. The change moves the row text of a backup closer to this rule: today it holds the full error.
- **ADR 38 decision 9 and ADR 212 decision 5** (ADR 365 and ADR 460 change its wording and its start entry): "A restore that fails writes an entry of the failure with the error code". Not owner-tagged. The owner tags in ADR 212 are on decisions 3 and 7. The reason of the restore entry is not part of this change: another change gives that entry one writer, and the reason follows it.

No conflict.

## Open questions

Open questions: none

These questions were considered:

- *Does the gauge count the backup that a restore makes first?* No. Such a backup can record damaged blobs, and it does not show that the schedule works.
- *Which value does the gauge have with no good backup, or with a failed read?* 0. So the alert rule fires.
- *Who is the subject of the entry of a failed backup?* The server, because a backup ends in a worker with no request. The entry names the backup ID.
