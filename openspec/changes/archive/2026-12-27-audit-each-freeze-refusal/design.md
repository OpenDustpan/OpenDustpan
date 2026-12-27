# Count each refusal and keep the wait stable

## ADR check

ADR 103 decision 4 says “A queued job waits with the reason `frozen`,
and dispatches after the freeze ends.” ADR 141 extends the freeze check
to schedules. See the proposal for the related decisions and the prior
rule for the audit count.

## Agent decisions

Both the gate and the store refusal reach `reconcileRun.denyFrozen`.
Use the return value of the private method `hold` as the single signal
that the transaction saved the entry. Only that result ends the write
path early. A wait describes the current holder. It cannot say whether
this pass wrote an entry. Keep the comparison in `Job.shows` inside
`hold`, where it prevents another job update.

Keep the existing action lookup and namespace fence for both paths.
A missing grant to change the job leaves the wait alone. A failed
transaction leaves the separate denial write to record the refusal.
A failed denial write counts a failure and keeps the job queued.
A concurrent change can end the freeze or move the job between the
refusal and the separate write. The entry records the observed refusal.
It gives no authority to change the job.

The test for both refusal paths must fail if the old comparison returns
before the audit write. The store tests count entries and job versions
after each pass. A type or a lint rule cannot prove the number of writes
across transactions. Keep the current interfaces and lint settings.
