## 0. Before the code

- [ ] 0.1 The project owner answers the open question on ADR 439 decision 1. The ADR gets the sentence, and ADR 44 gets the extension of its decision 1.
- [ ] 0.2 The hold and the late window of ADR 439 are on main.

## 1. Launcher

- [ ] 1.1 SECURITY. Find and open the file through the step child. Hostile table: link, pipe, directory, other user, a file of the source, a file that changes between the two reads. Remove each guard and show a failing test.
- [ ] 1.2 Upload the file after each kind of end of the step: exit code, timeout, cancel, lost claim.
- [ ] 1.3 The finish carries absent, `kept` or `lost`. A test for each failure of the upload shows `lost`.
- [ ] 1.4 A test shows that no log holds the content or a path that the step chose.

## 2. Server

- [ ] 2.1 Conformance tests of the port, then both SQL adapters.
- [ ] 2.2 SECURITY. The runner route. Hostile table for each layer: other claim, ended claim, step that did not start, wrong hash, too large, other bytes a second time.
- [ ] 2.3 The hold: from the finish, and from a refused last upload with no word of the launcher.
- [ ] 2.4 SECURITY. The release with a choice, in one transaction. Tests: no choice, newer version, missing right, old authentication, two releases at the same time, client-encrypted file. Each command of the 409 text runs in a test.
- [ ] 2.5 SECURITY. The download: rights, fresh authentication, job token, audit entry.
- [ ] 2.6 The retention keeps the file while the lock is held. The backup and the restore carry it.

## 3. End to end and docs

- [ ] 3.1 An e2e test with the real OpenTofu on both databases: the server refuses the last upload, the next apply is refused, `store` releases, and the next plan shows no change.
- [ ] 3.2 The same with client encryption, and the steps of the design that decrypt the file and push it.
- [ ] 3.3 A guide page: what to do after a state that was not stored. A test runs its commands.
- [ ] 3.4 `docs/reference/launcher.md`: the file, the reasons, and the risk of a state in the output.
- [ ] 3.5 Usability check of the path from the failed job to the released lock.
