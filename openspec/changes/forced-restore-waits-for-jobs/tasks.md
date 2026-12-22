## 0. Before the code

- [ ] 0.1 Read each fact of "Evidence" on the current main. Check: the pull request body lists the differences.
- [ ] 0.2 The owner confirms ADR 459, which extends ADR 38 decision 5. Check: the status line of ADR 459 says that the owner confirmed it. No code of section 1, 2 or 3 merges before that.

## 1. Count the jobs (first pull request)

- [ ] 1.1 Add `maintenance.Jobs.ActiveJobs` over the columns of the row, with its conformance cases for `apply`, `deliver`, `plan`, a canceling job, a damaged row in an apply phase and one in a plan phase. Check: `testActiveJobs...` in `pkg/job/jobtest` passes on SQLite and PostgreSQL.
- [ ] 1.2 Refuse an enter without `force` while such a job is active, and name each job and unit. Add the restore error code `maintenance.active-work`. Removal test: `TestEnterRefusesAnActiveJob` fails without the check. Denial entry test: `TestRestoreRefusedByAJobHasAnEntry`.
- [ ] 1.3 Refuse `POST /maintenance/enter` also with `force`, before the first cancel. Removal test: `TestForcedEnterCancelsNothingBeforeAJob`, with a job, an update and a workspace lock. Denial entry test: the same test reads the entry of the 409.
- [ ] 1.4 Test the two enters of the audit chain: `TestAuditChainStartWithAJob` and `TestAuditChainApprovalNamesAJob`.

## 2. Cancel and wait (same pull request, or the next one when the size is over the limit)

- [ ] 2.1 Add `CancelJob` with its conformance cases and its audit entry. Check: `testCancelJob...`: a dispatched job ends `canceled`, a running job goes to `canceling`, a second call writes no entry, a damaged row ends `canceled`.
- [ ] 2.2 Add the columns and the store methods with conformance cases: the first deadline wins, 101 jobs give 100 and a count of 1, the year 9999 counts as ended. Removal test: `testJobWaitStaleFence` in both dialects. No denial entry: a stale worker is no caller, and the log line of the lost claim names it.
- [ ] 2.3 Add the loop to the step `enter-maintenance`. Tests: `TestJobWait` with one case for each scenario of "Bounded wait" and "Restore does not wait longer than its deadline", with the name of the scenario.
- [ ] 2.3a Keep a stop in the wait out of `touchedLive`. Tests: `TestSaveAfterACanceledWait` and `TestSaveAfterAWaitWithNoFinish` on both stores: the state is saved after the restore ended. They fail when the events of the wait go to `audit_events`.
- [ ] 2.3b Leave the workspace lock and the Pulumi update of a job in the enter. Tests: `TestForcedEnterKeepsTheLockOfAJob` and `TestForcedEnterKeepsTheUpdateOfAJob`, before and after the deadline, with the warning, and a save with the old lease that is refused after the restore.
- [ ] 2.3c Store the hold before the first list, also with no job, under the exclusive write lock. Test: `TestForcedRestoreMeetsALateDispatch` on both stores: a dispatch that read no hold commits before the hold, the first list names the job, no update of a user is canceled before that, the operator cancels the restore, and the tool saves its state with an unchanged failover version. Test: `TestForcedRestoreWithNoJobHoldsStarts`: updates start again and again, and the enter needs one attempt. Both fail when the hold is stored after the first list.
- [ ] 2.3d Read the events of the wait in `afterApplyEntries` and in `appendEvents`. Tests: `TestAuditLogAfterACanceledWait`, with a finish write and with the sweep, and `TestAuditLogAfterAForcedRestore`. Conformance cases for `RecordRestoreJobWaitEvent` and `RestoreJobWaitEvents`: order, a repeated object, the bound, a stale fence, an unknown restore.
- [ ] 2.4 Add the hold to `checkDispatch` in `internal/store/jobstore/rules.go`, the error `job.ErrRestoring` and the wait reason `restore`, with `waitOf` in `pkg/job/service_start.go` and `afterRefusedDispatch` in `pkg/job/reconcile.go`. Removal test: `testDispatchDuringAJobWait`, with an apply of each tool, a plan of an OpenTofu job that stays queued, and a plan of a Pulumi job that dispatches. Test: `TestDriftScheduleDuringAJobWait` counts no failed check. No denial entry: the job stays queued and shows the reason, as for a busy unit. Check: the round trips of a dispatch do not change.
- [ ] 2.4a Add the hold to the start of an update and to the lock of a workspace. Removal tests: `testStartUpdateDuringAJobWait` and `testLockWorkspaceDuringAJobWait` on both stores, with a `pulumi preview`, a save and an unlock that pass, and a `tofu plan` that is refused. Denial entry tests: one for each API. Check: the round trips of both starts do not change, and the e2e suite shows the text that `pulumi up` and `tofu apply` print.
- [ ] 2.5 Add the audit entries of the design, before and after the swap. Check: after a restore, the audit log names each job that was left.
- [ ] 2.6 Add `jobWait` and the warnings to the API, the API description and the clients, and the line of the CLI. Check: `make clients-check`, and a CLI test with the exact line.
- [ ] 2.8 Add the e2e step: a real launcher applies, a forced restore waits, the tool saves its state, the restore succeeds. Confirmed by: CI.
- [ ] 2.9 Write the page `docs/guides/backup-restore-upgrade.md`, the wait reason in `docs/reference/jobs-api.md` and the freeze guide. The guide says that a person with `server:restore` and without `job:cancel` cancels jobs with `--force`. It also says that a cancel of a waiting restore keeps the jobs canceled, that the operator waits for the state `failed` before the second start, that this start uses these cancels, when the hold ends in each case, and that `tofu plan` is refused during the wait and `pulumi preview` is not. Usability check: an operator follows the page alone, and the result is in the pull request.
- [ ] 2.10 Add the term **Job wait** to `GLOSSARY.md` with its _Avoid_ line. Check: `make docs-lint`.

## 3. Skip the wait (its own pull request, right after)

- [ ] 3.1 Add `skipJobWait` to the API and `--skip-job-wait` to the CLI. The help says that running tools are killed and that their last state can be lost. Removal test for each of the two checks that it needs `force`. Denial entry test: the refused start has an entry.
- [ ] 3.2 Add the audit entry of the skip. Check: the entry names the person and each job, and it is in the log after the swap.
- [ ] 3.3 Add the flag to the guide and to the e2e step. Usability check as in 2.9.
