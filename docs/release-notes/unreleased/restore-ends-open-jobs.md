### A restore ends the open jobs that change something

- A restore ends each apply, each destroy and each write-back that had not
  ended in the backup. A plan, a refresh and a drift check stay open.
  A write-back that waits for its state version stays open too.
- When the change of such a job had started, the job ends `failed`, and the restore
  locks its OpenTofu workspace. This is true for a change that started before the
  backup, and for a change that ran on the live server when the restore replaced the
  data. When the server cannot read the live record of the job, it does the same.
  The lock stays until a person ends it with a force-unlock. The field
  `restored.live` of the job gives its live state and its step.
- A workspace whose job exists only in the live data gets no lock.
- When the commit of a write-back had started in the backup, the server closes its review
  request and deletes its branch after the restore. It keeps a branch to which a
  person pushed. A copy of the backup in a second installation does this too, also
  for a review request that the first installation still uses. The page below
  gives the steps that prevent it.
- What to do: after a restore, examine each stack and workspace whose job ran
  after the backup, also when the job is `canceled`. For a write-back, examine its
  branch in git. Then examine the resources of each locked workspace, use
  `tofu force-unlock`, and start a new job. The page
  `docs/guides/backup-restore-upgrade.md` gives the steps.
