## 0. Decisions

- [ ] 0.1 Get the answers to both open questions of `proposal.md`, write them there, and set the section to "none". No code before that.
- [ ] 0.2 Get an independent security review of `design.md`, with the table of the write paths compared with the code.

## 1. Store and domain

- [ ] 1.1 SECURITY. Add the table and the port, with a conformance suite: insert at the recorded start, one row for each job and phase, delete at a success, open at each other end. Check: a test for each way that a job can end, on both stores, and one for a job whose lease ended with no other event.
- [ ] 1.2 SECURITY. Add the function that says if a row blocks, with hostile cases: missing job, damaged row, claim ended before the job, clock at the end of the lease. Check: each guard has a test that fails without it.
- [ ] 1.3 SECURITY. Refuse on each path of the table in `design.md`. Check: one table test for all paths and both stores, the test of the list of routes, and a race of a new lock and the opening of a hold.
- [ ] 1.4 Concurrent applies. Check: a claim that was live before the hold saves its state, and a new claim is refused.
- [ ] 1.5 Read `leaseLost` in the runner API. Check: a finish with it and with success keeps the hold.

## 2. Release and report

- [ ] 2.1 SECURITY. Add the release route, the service and the CLI command. Check: a hostile table for each layer, and a denied audit entry for each refusal.
- [ ] 2.2 SECURITY. Refuse the force-unlock without a reason and the cancel of a Pulumi update on a held unit. Check: the real CLIs show the command of the release.
- [ ] 2.3 Add the fields of the job document and the unit document, the wait reason and the notification. Check: each opening gives one event and one audit entry.

## 3. End to end and docs

- [ ] 3.1 Kill a real apply of each tool in e2e, let the lease end, and check the refusal of a second apply, the release and the next apply. This includes the real kill of task 3.1 of `launcher-late-result`, without its late window.
- [ ] 3.2 Write the section "A change with no confirmed end" in `docs/guides/runners.md`, the reference pages and the term "Change hold" in `GLOSSARY.md`. Run the commands of the page as written.
- [ ] 3.3 Agent pre-run of the usability check. Move the human step to `openspec/changes/person-steps/tasks.md`.
- [ ] 3.4 Check: `make check` passes with zero findings.
