### A restore ends the open jobs that change something

- A restore ends each apply, each destroy and each write-back that had not
  ended in the backup. A plan, a refresh and a drift check stay open.
- When the change of such a job had started, the restore locks its OpenTofu
  workspace. The lock stays until a person ends it with a force-unlock.
- What to do: after a restore, examine the resources of each locked workspace,
  use `tofu force-unlock`, and start a new job. The page
  `docs/guides/backup-restore-upgrade.md` gives the steps.
