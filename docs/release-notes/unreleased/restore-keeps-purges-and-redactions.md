### A restore does not bring back purged and redacted content

- A restore of a backup from before a purge purges the stack or the workspace
  again. A restore of a backup from before a redaction redacts the plan or the
  log version again. Earlier builds made the content readable again.
- A backup from before this build does not restore on this build.
- A purge from before this build has no record, so a restore can bring its unit
  back.
- A backup of another installation can hold a purge or a redaction of content
  that is live here. When the content was live immediately before the restore,
  the restore does not apply the record, and the audit log names it with
  `restore:stop-shred`.
- The content stays in the backups from before the purge or the redaction.
- What to do: make a new backup after the upgrade. After a restore, purge again
  each unit that an earlier build purged after the backup. Delete the old
  backups when nobody may have the content.
