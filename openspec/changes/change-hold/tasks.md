## 0. Decisions

- [x] 0.1 Get the answers to the open questions of `proposal.md`, and write them there.
- [x] 0.3 Write ADR 474 with the scope, the restore and the release route, each with the tag "(lead)". Check: `make adr-index` and `make docs-lint` pass.
- [ ] 0.2 Get an independent security review of `design.md`, with the table of the write paths compared with the code.

## 1. Store and domain

- [ ] 1.1 SECURITY. Add the table and the port, with a conformance suite: insert at the recorded start with its scope, one row for each job and phase, an end at a signed result, open at each other end. Check: a test for each way that a job can end, on both stores, and one for a job whose lease ended with no other event.
- [ ] 1.2 SECURITY. Add the function that says if a row blocks, with hostile cases: missing job, damaged row, claim ended before the job, clock at the end of the lease, a live job that holds only a claim. Check: each guard has a test that fails without it.
- [ ] 1.3 SECURITY. Refuse on each path of the table in `design.md`. Check: one table test for all paths and both stores, the test of the list of routes, and a race of a new lock and the opening of a hold.
- [ ] 1.4 Concurrent applies: a runner job and a claim of the local wrapper, because the index `jobs_one_change` allows one changing job for each unit. Check: the wrapper claim that was live before the hold saves its state, and a new claim is refused.
- [ ] 1.5 Needs `launcher-late-result` on main. Read `leaseLost` in the runner API. Check: a finish with it and with success keeps the hold.
- [ ] 1.6 SECURITY. Add the schedule `change-hold.open`. Check: a job whose runner died, with no other runner, gets one event and one audit entry, and so does a damaged job.
- [ ] 1.7 SECURITY. Keep the hold after a success in which a changing step has the exit code -1 or 137. Check: a phase with a step that may fail.
- [ ] 1.8 SECURITY. Add the scope. Check: a claim that overlaps an open address set fails and names the ended claim, a disjoint claim passes, a normal lock fails, an incomplete set holds the whole unit, and a later state lock widens the scope.
- [ ] 1.9 End a hold with an address set at the end of a refresh job that succeeded. Check: a hold on the whole unit stays, a refresh that fails ends nothing, and a test shows that a refresh does not find a resource outside the state.
- [ ] 1.11 SECURITY. The exception for a refresh job. Check: only a job that the server started with the operation refresh passes, only for a hold on an address set, and only for its own state write. A job of another operation that names itself a refresh, and a refresh from a person's machine, are refused.
- [ ] 1.10 SECURITY. Restore. Check on both stores: a hold set after the backup stays, a released one stays released, a new installation gets the holds of the backup, and the result lists the units.

## 2. Release and report

- [ ] 2.1 SECURITY. Add the release route, the service and the CLI command. Check: a hostile table for each layer, and a denied audit entry for each refusal.
- [ ] 2.2 SECURITY. Refuse the force-unlock without a reason and the cancel of a Pulumi update on a held unit. Check: the real CLIs show the command of the release.
- [ ] 2.3 Add the fields of the job document and the unit document, the wait reason and the notification. Check: each opening gives one event and one audit entry.

## 3. End to end and docs

- [ ] 3.1 Kill a real apply of each tool in e2e, let the lease end, and check the refusal of a second apply, the release and the next apply. This includes the real kill of task 3.1 of `launcher-late-result`, without its late window.
- [ ] 3.2 Write the section "A change with no confirmed end" in `docs/guides/runners.md`, the reference pages and the term "Change hold" in `GLOSSARY.md`. Run the commands of the page as written.
- [ ] 3.3 Agent pre-run of the usability check. Move the human step to `openspec/changes/person-steps/tasks.md`.
- [ ] 3.4 Check: `make check` passes with zero findings.
