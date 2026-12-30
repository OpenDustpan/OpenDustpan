## 0. Decisions

- [x] 0.1 Get the answers to the open questions of `proposal.md`, and write them there.
- [x] 0.3 Write ADR 474 with the scope, the restore and the release route, each with the tag "(lead)". Check: `make adr-index` and `make docs-lint` pass.
- [x] 0.2 Get an independent security review of `design.md`, with the table of the write paths compared with the code.

## 1. Store and domain

- [x] 1.1 SECURITY. Add the table and the port, with a conformance suite: insert at the recorded start, one row for each job and phase, an end at a signed result only while the row is not open, open at each other end. Check: a test for each way that a job can end, on both stores, and one for a job whose lease ended with no other event. `TestChangeHoldConformance` checks the phase ends and lease expiry without another poll. `TestChangeHoldStopsTheJobs` checks insert rollback, a signed result after a hold opened and a retry after an audit or notification failure.
- [x] 1.2 SECURITY. Add the function that says if a row blocks, with hostile cases: missing job, damaged row, claim ended before the job, clock at the end of the lease, a live job that holds only a claim. Check: each guard has a test that fails without it.
- [x] 1.3 SECURITY. Refuse on each path of the table in `design.md`. Check: `TestChangeHoldStopsEachWritePath` and `TestChangeHoldStopsTheJobs` on both stores, `TestChangeHoldWritePaths` for the route inventory, and the race of a new lock and the opening of a hold in `TestChangeHoldConformance` on both stores. Task 2.2 covers force-unlock and cancel.
- [ ] 1.4 Concurrent applies: a runner job and a claim of the local wrapper, because the index `jobs_one_change` allows one changing job for each unit. Check: the wrapper claim that was live before the hold saves its state, and a new claim is refused.
- [x] 1.5 Read `leaseLost` from the signed finish in the runner API. Keep the hold on success or failure, even with a live claim and an exit code of the tool. Check: `TestFinishReportsLostLease` and `TestChangeHoldConformance`.
- [x] 1.6 SECURITY. Add the schedule `change-hold.open`. Check: a job whose runner died, with no other runner, gets one event and one audit entry, and so does a damaged job. `TestJobScheduleChangeHoldRuns` checks the schedule and its stored grant. `TestChangeHoldStopsTheJobs` checks the audit entry and notification on both stores.
- [x] 1.7 SECURITY. Keep the hold after a success in which a changing step has the exit code -1 or 137. Check: a phase with a step that may fail.
- [x] 1.8 A drift check never ends a hold. Check: in `TestChangeHoldConformance` on both stores, a drift check succeeds on a held unit. The hold stays open and the next changing refresh stays queued.
- [x] 1.9 SECURITY. Restore. Check on both stores: a hold set after the backup stays, a released one stays released, a new installation gets the holds of the backup, and the result lists the units.
- [x] 1.10 Say "no state was stored after the apply" in the reason of a job whose changing step ended with an exit code of its own and that stored no state version. Check: in `TestChangeHoldConformance` on both stores, each tool ends the hold with or without a version. An earlier write, a pending version and a journal batch do not count. A built checkpoint counts. A failed exit keeps the failure message.

## 2. Release and report

- [x] 2.0 SECURITY. Write a version with a new lineage at a release when no state lock exists, and refuse the release while another holder has a lock or a live claim. Check: both cases on both stores, an old state file after the release, and an old state lock of another holder, which the force-unlock with a reason removes while the hold stays. On SQLite and PostgreSQL, `TestChangeHoldStopsEachWritePath` covers the other lock and claim, a reasoned force-unlock and the sealed workspace release. The old file fails even with serial 999.
- [x] 2.0a SECURITY. Let the release end the hold of a deleted unit, and a row that the server cannot decode. Check: hold, delete, release and undelete on both stores, and the release of a row with an unknown code. A normal delete must refuse an active hold. `TestChangeHoldRestore` brings a deleted workspace back under a retained installation hold. On SQLite and PostgreSQL, `TestHoldReleaseHTTP` also verifies that a person can release an unknown opening code on a deleted workspace with a verifiable identity, then restore it. A corrupt backup still fails validation.
- [x] 2.0b Show the held units of a restore in its report and in its API answer, as for the changed runners. Check: a restore with a held unit lists it. See `TestRestoreAuditsHeldUnits`, `TestRestoreAnswerReportsHeldUnits` and `TestRestorePrintsHeldUnits`.
- [ ] 2.1 SECURITY. Add the release route, the service and the CLI command. Check: a hostile table for each layer, and a denied audit entry for each refusal.
- [ ] 2.2 SECURITY. Refuse the force-unlock without a reason and the cancel of a Pulumi update on a held unit. Check: the real CLIs show the command of the release. Pulumi shows it. OpenTofu 1.10.10, 1.11.14 and 1.12.12 hide the 409 detail on both backends. `TestTofuForceUnlockUnderHold` checks the command in the response and verifies that the lock stays. Display in OpenTofu remains open.
- [x] 2.3 Add the fields of the job document and the unit document, the wait reason and the notification. Check: each opening gives one event and one audit entry. On SQLite and PostgreSQL, `TestChangeHoldConformance`, `TestChangeHoldStopsTheJobs` and `TestChangeHoldRestore` check the phase ends, wait reason, sweep and restore. A restore keeps the fence without disclosing a job to a missing or mismatched owner. `TestJobDocumentReportsOpenHold` and `TestUnitHoldPage` check the two documents.

## 3. End to end and docs

- [ ] 3.1 Kill a real apply of each tool in e2e, let the lease end, and check the refusal of a second apply, the release and the next apply. This includes the real kill of task 3.1 of `launcher-late-result`, without its late window.
- [ ] 3.2 Write the section "A change with no confirmed end" in `docs/guides/runners.md`, the reference pages and the term "Change hold" in `GLOSSARY.md`. Run the commands of the page as written.
- [x] 3.3 Agent pre-run of the usability check. See the [CLI and SQLite transcript](usability.md) for the two releases, the denied read, the audit and the error help gap. The human walk is in `person-steps`.
- [ ] 3.4 Check: `make check` passes with zero findings.
