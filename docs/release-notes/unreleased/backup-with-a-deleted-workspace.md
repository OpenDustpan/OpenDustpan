### A backup with a deleted OpenTofu workspace

- Earlier builds could not back up an installation while a deleted OpenTofu
  workspace with state was in its retention period. Each backup ended `failed`
  with "workspace not found". A restore of an earlier backup failed too, because
  a restore first takes a backup of the live data.
- This build backs up the state of the deleted workspace. After a restore of
  that backup a person can bring the workspace back, as before.
- What to do: look for failed backups with `GET /api/dustpan/v1/backups`, and
  run a backup after the upgrade.
