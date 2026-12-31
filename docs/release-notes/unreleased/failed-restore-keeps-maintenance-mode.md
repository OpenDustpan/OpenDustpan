### A failed restore can keep maintenance mode

- When a restore fails between its swap and the end of its checks, the
  installation now stays in maintenance mode. Earlier builds left the mode, also
  when the restored data did not pass its checks.
- In this state, `POST /api/dustpan/v1/maintenance/leave` needs the ID of the
  restore. A leave with an empty body answers 409 with the code
  `maintenance.restore-unchecked`.
- What to do: change a script that leaves maintenance mode after a restore. The
  script first waits until the restore has ended. While the checks run,
  `GET /api/dustpan/v1/maintenance` names no restore and each leave answers 409.
  Then read `GET /api/dustpan/v1/maintenance` and prefer a restore of another
  backup whose data passes its checks. An explicit leave with the exact ID of
  the failed restore is an override that acknowledges the risk. It does not
  check the data, and the failed state and its warning stay. The page
  `docs/guides/backup-restore-upgrade.md` has the steps.
- Do not start an upgrade while a restore runs. Do not start a restore while
  nodes of two versions run. An older node can finish a restore that a newer
  node started and leave maintenance mode before anyone checks the data.
  Wait until every node runs the new version before you start a restore.
