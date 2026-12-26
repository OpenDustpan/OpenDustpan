### A failed restore can keep maintenance mode

- When a restore fails between its swap and the end of its checks, the
  installation now stays in maintenance mode. Earlier builds left the mode, also
  when the restored data did not pass its checks.
- In this state, `POST /api/dustpan/v1/maintenance/leave` needs the ID of the
  restore. A leave with an empty body answers 409 with the code
  `maintenance.restore-unchecked`.
- What to do: change a script that leaves maintenance mode after a restore. Read
  `GET /api/dustpan/v1/maintenance`, check the data, and then send the ID. The
  page `docs/guides/backup-restore-upgrade.md` has the steps.
- Do not start a restore while nodes of two versions run.
