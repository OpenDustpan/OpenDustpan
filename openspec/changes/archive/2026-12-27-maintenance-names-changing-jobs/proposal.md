# Name the jobs that change resources before maintenance mode starts

Issue: #6395.

## Why

**Persona: installation operator.** An operator enters maintenance mode or starts a restore. The server looks for running updates and runs, and it does not look for jobs. A job can change resources and hold no lock of its workspace, for example when its state is in another backend. The entry then answers 200. The runner cannot renew its claim in maintenance mode, so the launcher kills the tool when the claim ends.

Evidence, with a real server, the real launcher and OpenTofu 1.12.12, a lease of 90 seconds, on SQLite and PostgreSQL:

- An entry during a slow apply answered 200. The launcher lost the claim after 85 seconds, stopped the tool with SIGKILL and ended with exit code 69. The resource that the apply had made was not in the state. The job is `failed`.
- A restore without `--force` during the same apply succeeded in 4 seconds, with the same result for the job.

## What changes

1. **API.** `POST /api/dustpan/v1/maintenance/enter` without `force` answers 409 with `maintenance.active-work` while a runner or the server holds a job in a phase that changes resources. The text names each job, its unit and its phase, and gives the ways out. With `force`, the entry goes on as before, and the new field `jobsLeft` names the jobs that can lose their result. The approval of a change of the audit chain follows the same rule.
2. **CLI.** `opendustpan restore` without `--force` stops with the same text. Its help says to wait or to cancel the job, and says what `--force` can cost.
3. **Docs page.** `docs/guides/backup-restore-upgrade.md` has the section "Jobs and maintenance mode". `docs/guides/audit-log.md` names the rule for a change of the audit chain.
4. **Audit log.** An entry with `force` writes one entry in `@server` that names the jobs. A restore with `--force` writes one entry for each job, and a refused restore gives the reason.
5. **Console.** Not in this change. The console can show `jobsLeft` later.

## Fix boundary

- The entry with `force` does the same as before. It only names the jobs.
- A plan, and a job that no runner holds, do not count.
- The launcher does not change.

## Out of scope

- Whether `force` must also refuse, and what a restored job says after a forced restore. Issue #5758 has these questions.
- One switch that stops new jobs in the whole installation. Issue #6395 has the idea.
- An entry while the state is already maintenance refuses nothing, as before. It names the running jobs in `jobsLeft`.

## Check

- The conformance suite of the job port gives the jobs that count, on both stores.
- A race test starts the claim of a job and maintenance mode at the same moment: two instances on PostgreSQL, one server on SQLite, because SQLite allows one server on a database.
- The e2e test `TestMaintenanceNamesChangingJobs` calls the entry and the restore command while a runner holds an apply.
- For Pulumi, the code was read and no apply was run. The rule reads the phase of the job and not its tool.

## ADR check

- **ADR 38 decision 5.** Not owner-tagged. "The server does not enter maintenance mode while an update or a run is active, unless the request sets `force`." The change uses this rule for one more kind of active work. "With `force`, the server cancels the active updates and runs first, and the response names them" stays as it is.
- **ADR 439 decision 1 (owner).** It gives the outcome of an apply that failed inside the fence. The change decides no outcome of a job.
- **ADR 212.** A restore with `--force` keeps its steps and gets more audit events.

No conflict.

## Open questions

Open questions: none

- Does a job count that a runner has not claimed? No. The runner gets its phase only after the write that makes the job running, and maintenance mode refuses that write.
- Does a job count after its lease ended? Yes, until the server stores the end of the job, because the tool can still run.
- Does the entry need a new role? No. The caller has `server:maintenance` on the installation, and the answer already names stacks and workspaces.
