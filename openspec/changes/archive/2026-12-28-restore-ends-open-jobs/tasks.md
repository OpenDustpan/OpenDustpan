## 1. The swap

- [x] 1.1 SECURITY. End the open jobs in the swap of both stores and both kinds of restore. Check: `TestJobRestoreEnds` in `internal/store/sqlite` and `internal/store/postgres`. The guard is the end of the jobs. Without it, a runner claims the queued apply and the test fails. The entry `restore:end-job` of each job is part of the check.
- [x] 1.2 Count the jobs and the locks in the swap record, the restore record, the API, the command and the audit log. Check: `TestRestoreReportsTheJobs`, `TestRestoreFailedAfterItsSwapReportsTheJobs`, `TestRestoreAnswerCarriesTheJobs`, `TestWriteRestoredJobs`.

## 2. The lock

- [x] 2.1 SECURITY. Set the lock of a restore, keep it through a later restore and show it in the inventory. Check: `TestJobRestoreEnds`.
- [x] 2.2 SECURITY. Refuse the holder in the workspace service. Check: `TestNobodyHoldsTheLockOfARestore`, `TestRestoreOfAVersionUnderTheLockOfARestore`, `TestForceUnlockEndsTheLockOfARestore`.
- [x] 2.3 SECURITY. Refuse the holder in both adapters, with a denial entry. Check: `TestNobodyHoldsTheLockOfARestore` in each adapter, `TestUnlockOfTheLockOfARestoreIsAudited`.
- [x] 2.4 Let an operator enter maintenance mode under such a lock. Check: `TestEnterPassesUnderTheLockOfARestore`.

## 3. The runner

- [x] 3.1 SECURITY. Refuse a late report and keep its result in the audit log. Check: `TestLateReportAfterARestore`, `TestLateReportTwiceKeepsOneEntry`, `TestForgedLateReportKeepsNoResult`, `TestRestoredJobGetsNoMoreTime`.
- [x] 3.2 SECURITY. Refuse the apply claim of a job that a restore ended, on each layer alone. Check: the case of the job tokens in the restore suite, the operations and the claims in `TestJobRestoreEnds`, each on both stores, and `TestRestoredJobGetsNoClaim` for the route.
- [x] 3.3 SECURITY. Limit the late reports: the rate of the session, and no row for an unknown step. Check: `TestLateReportsHaveTheRateOfTheSession`, `TestLateReportOfAnUnknownStepKeepsNoMark`.
- [x] 3.4 Start the cleanup of a write-back that the restore ends. Check: `TestJobRestoreEnds`.
- [x] 3.5 End the open proxy logs of a job that the restore ends. Check: `TestJobRestoreEnds`.

## 4. User path

- [x] 4.1 Add the page text to `docs/guides/backup-restore-upgrade.md`. Check: `make docs-lint`.
- [x] 4.2 Add an e2e step: a backup during an apply, a restore, a refused `tofu apply`, a force-unlock and an apply that passes. Check: `TestRestoreDuringAnApply`. The server starts plan jobs only, so the step writes the apply job to the database.
