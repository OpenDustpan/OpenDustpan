### A restore ends the open jobs that change something

- A restore ends each apply, each destroy and each write-back that had not
  ended in the backup. A plan, a refresh and a drift check stay open.
  A write-back that waits for its state version stays open too.
- When the change of such a job had started, the restore locks its OpenTofu
  workspace. The lock stays until a person ends it with a force-unlock.
- When the commit of a write-back had started, the server closes its review
  request and deletes its branch after the restore. It keeps a branch to which a
  person pushed. A copy of the backup in a second installation does this too, also
  for a review request that the first installation still uses. The page below
  gives the steps that prevent it.
- What to do: after a restore, examine each stack and workspace whose job ran
  after the backup, also when the job is `canceled`. For a write-back, examine its
  branch in git. Then examine the resources of each locked workspace, use
  `tofu force-unlock`, and start a new job. The page
  `docs/guides/backup-restore-upgrade.md` gives the steps.
