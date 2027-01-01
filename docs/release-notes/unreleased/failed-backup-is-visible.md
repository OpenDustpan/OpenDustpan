### A failed backup shows its cause

- Each failed backup now has a cause, and an error text that names the step and
  the object. The server log, the audit log and the new metric
  `dustpan_backup_failures_total` have the same cause.
- The new metric `dustpan_backup_last_success_timestamp_seconds` shows the time
  of the last good backup. `docs/guides/observe.md` has two alert rules.
- A restore that stops because its backup of the live data failed now says so,
  gives the cause and says that the live data did not change. Its error code is
  `restore.pre-backup-failed`.
- What to do: add the two alert rules. The first one fires until the first good
  backup.
