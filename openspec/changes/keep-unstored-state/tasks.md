## 0. Before the code

- [ ] 0.1 The project owner answers the three open questions. ADR 439, ADR 368 and ADR 133 get the sentences. ADR 26 decision 3 gets the case of the lead. `make docs-lint` passes.
- [ ] 0.2 The hold and the late window of ADR 439 are on main. `openPlanFile` is on main.

Each SECURITY task has, for each guard, a removal test and a test of the denial entry in the audit log.

## 1. Launcher

- [ ] 1.1 SECURITY. Find and open the file through the step child. Hostile table: link, pipe, directory, other user, a file of the source, a file that changes between the two reads. Remove each guard and show a failing test.
- [ ] 1.2 Upload the file after each kind of end of the step: exit code, timeout, cancel, lost claim.
- [ ] 1.3 A step that left a file ends the phase: a test with two steps that change resources and `allowFailure`.
- [ ] 1.4 The finish carries absent, `kept` or `lost`. A test for each failure of the upload shows `lost`.
- [ ] 1.5 A test shows that no log holds the content or a path that the step chose.

## 2. Server

- [ ] 2.1 Conformance tests of the port, then both SQL adapters.
- [ ] 2.2 SECURITY. The runner route. Hostile table for each layer: other claim, ended claim, step that did not start, wrong hash, too large, other bytes a second time.
- [ ] 2.3 SECURITY. The hold, with the five properties of the design; add each one that is missing. It stays from the finish, from a refused last upload with no word of the launcher, and after a kept file with no finish. A second run asks for the lock between the unlock of OpenTofu and the upload, and gets a refusal. A disjoint claim starts. The force-unlock ends the hold with and without a lock that is left. The alert and the fields of the job and the workspace are there.
- [ ] 2.4 SECURITY. The store of the file, in one transaction. A test for each row of the table in the design, each missing right, a job token, the job of another workspace, two stores at the same time, a store at the same time as the force-unlock, a gate, and a manual lock.
- [ ] 2.5 SECURITY. The download: rights, job token, audit entry.
- [ ] 2.6 The backup and the restore carry the file, the record and the hold, on both databases.
- [ ] 2.7 Each place of the table "While nobody stored the file" names it: the workspace document, the alert, the lock information of the HTTP backend, the answer of each force-unlock route and the audit entry. `tofu force-unlock` still works with the added `meta`. An issue in the console repository asks for the text in its dialog.
- [ ] 2.8 The CLI commands, with the question of `workspace force-unlock` when a file waits. A test runs each command that the job page and the alert name. The API description and the clients come from a new run of their generators.

## 3. End to end and docs

- [ ] 3.1 An e2e test with the real OpenTofu on both databases, with the HTTP backend and with the `cloud` block: the server refuses the last upload, the next apply is refused, a person stores the file and releases the workspace, and the next plan shows no change.
- [ ] 3.2 The same with client encryption, and the steps of the design that decrypt the file and push it.
- [ ] 3.3 A guide page: what to do after a state that was not stored. A test runs its commands. The deletion of `plain.tfstate` is in the block of the push. The restore guide says that a backup during an apply restores a held workspace. `GLOSSARY.md` gets the term "kept state". The change `operation-lifecycle` names the hold.
- [ ] 3.4 `docs/reference/launcher.md`: the file, the reasons, and the risk of a state in the output.
- [ ] 3.5 Usability check of the path from the failed job to the released lock.
