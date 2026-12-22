## 0. Before the code

- [ ] 0.1 Read each fact of "Evidence" on the current main. Check: the pull request body lists the differences.
- [ ] 0.2 The owner confirms ADR 459, which extends ADR 38 decision 5. Check: the status line of ADR 459 says that the owner confirmed it. No code of section 1, 2 or 3 merges before that.

## 1. Count the jobs (first pull request)

- [ ] 1.1 Add `maintenance.Jobs.ActiveJobs` with its conformance cases for `apply`, `deliver`, `plan`, a canceling job and a damaged row. Check: `go test ./pkg/job/jobtest ./internal/store/sqlite ./internal/store/postgres` fails on main and passes.
- [ ] 1.2 Refuse an enter without `force` while such a job is active, and name each job. Add the restore error code `maintenance.active-work`. Removal test: `TestEnterRefusesAnActiveJob` fails without the check. Denial entry test: the audit entry of the refused restore has the outcome of the refusal and names the job.

## 2. Cancel and wait (same pull request, or the next one when the size is over the limit)

- [ ] 2.1 Add `CancelJob` with its conformance cases and its audit entry. Check: a dispatched job ends `canceled`, a running job goes to `canceling`, a second call writes no entry.
- [ ] 2.2 Add the columns and the two store methods with conformance cases: the first deadline wins, a stale fence writes nothing. Removal test of the fence check in both dialects.
- [ ] 2.3 Add the loop to the step `enter-maintenance`. Check: a test for each scenario of "Bounded wait" and "Restore always goes on".
- [ ] 2.4 Add the hold to `checkDispatch` in `internal/store/jobstore/rules.go`, the error `job.ErrRestoring` and the wait reason `restore`, with `waitOf` in `pkg/job/service_start.go` and `afterRefusedDispatch` in `pkg/job/reconcile.go`. Removal test: a dispatch during the wait succeeds without the check. Check: the round trips of a dispatch do not change.
- [ ] 2.5 Add the audit entries of the design, before and after the swap. Check: after a restore, the audit log names each job that was left.
- [ ] 2.6 Add `jobWait` and the warnings to the API, the API description and the clients, and the line of the CLI. Check: `make clients-check`, and a CLI test with the exact line.
- [ ] 2.7 Let `POST /maintenance/enter` with `force` cancel, answer 409, and pass old cancels and unreadable rows. Check: a handler test for each.
- [ ] 2.8 Add the e2e step: a real launcher applies, a forced restore waits, the tool saves its state, the restore succeeds. Confirmed by: CI.
- [ ] 2.9 Write the page `docs/guides/backup-restore-upgrade.md`, the wait reason in `docs/reference/jobs-api.md` and the freeze guide. The guide says that a person with `server:restore` and without `job:cancel` cancels jobs with `--force`. It also says that a cancel of a waiting restore keeps the jobs canceled, and that a second start uses these cancels. Usability check: an operator follows the page alone, and the result is in the pull request.
- [ ] 2.10 Add the term **Job wait** to `GLOSSARY.md` with its _Avoid_ line. Check: `make docs-lint`.

## 3. Skip the wait (its own pull request, right after)

- [ ] 3.1 Add `skipJobWait` to the API and `--skip-job-wait` to the CLI. The help says that running tools are killed and that their last state can be lost. Removal test for each of the two checks that it needs `force`. Denial entry test: the refused start has an entry.
- [ ] 3.2 Add the audit entry of the skip. Check: the entry names the person and each job, and it is in the log after the swap.
- [ ] 3.3 Add the flag to the guide and to the e2e step. Usability check as in 2.9.
