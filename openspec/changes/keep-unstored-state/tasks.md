## 0. Before the code

- [x] 0.1 Record the three owner decisions and manual write in RFC 161 and ADR 481. Verify the links to ADRs 26, 133, 368 and 439 with `make docs-lint`.

- [ ] 0.2 The hold and the late window of ADR 439 are on main. `openPlanFile` is on main.

Each SECURITY task has, for each guard, a removal test and a test of the denial entry in the audit log.

## 1. Launcher

- [ ] 1.1 SECURITY. Find and open the file through the step child. Hostile table: link, pipe, directory, other user, a file of the source, a file that changes between the two reads. Remove each guard and show a failing test.
- [ ] 1.2 Upload the file after each kind of end of the step: exit code, timeout, cancel, lost claim.
- [ ] 1.3 A step that left a file ends the phase: a test with two steps that change resources and `allowFailure`.
- [ ] 1.4 The finish carries absent, `kept` or `lost`. A test for each failure of the upload shows `lost`.
- [ ] 1.5 A test shows that no log holds the content or a path that the step chose.
- [ ] 1.6 SECURITY. A test shows that the launcher refusal path records the loss reason, size and SHA-256 in the job record and never the content. Remove that write and show a failing test.

## 2. Server

- [ ] 2.1 Conformance tests of the port, then both SQL adapters.
- [ ] 2.2 SECURITY. Test signed upload, wrong session, attempt, invocation, claim, digest, size, missing start, takeover, finish and deadline. Race identical and different retries. Verify provenance and denial audit. Remove each guard and show a failure at each layer.
- [ ] 2.3 SECURITY. Test atomic start, incomplete and disjoint scopes, lock release, exit zero, missing final save, lease loss, refused upload, refresh and missing finish. Remove each guard and verify denial audit at each layer.
- [ ] 2.4 SECURITY. Race store with release and a second store. Test digest, parent, lineage, serial jumps, duplicate version, partial claim, late receipt, gates, manual lock, wrong workspace and rights. Remove each guard and verify denial audit at each layer.

- [ ] 2.5 SECURITY. Test reveal rights, revocation, job token refusal and audit before download. Remove each guard and verify denial audit at each layer.
- [ ] 2.6 SECURITY. On SQLite and PostgreSQL test restore with live holds, releases, old sessions, stale writers, evidence and keys. Test retention across job cleanup, expiry warning and blocked deletion. Remove each guard and verify denial audit at each layer.
- [ ] 2.7 SECURITY. Race release with a competing writer and changed job set. Test reason, rights, reconciliation without a file, new lineage, late evidence after release and audited success. Remove each guard and verify denial audit at each layer.
- [ ] 2.8 Test every displayed command, warning and HTTP lock message. Verify that the CLI distinguishes lock release from hold release. Regenerate the API description and clients.

## 3. End to end and docs

- [ ] 3.1 An e2e test with a mounted runner and the real OpenTofu on both databases, with the HTTP backend and with the `cloud` block: the server refuses the last upload, the next apply is refused, a person stores the file and releases the workspace, and the next plan shows no change.
- [ ] 3.2 Test client encryption, exact bytes and local comparison. Prove release fails closed without a new lineage.
- [ ] 3.3 Test the guide commands for comparison, reconciliation, protected imports, release and restore. Add “kept state” with its Avoid line to `GLOSSARY.md`. Run `make docs-lint`.

- [ ] 3.4 `docs/reference/launcher.md`: the file, the reasons, and the risk of a state in the output.
- [ ] 3.5 Usability check of the path from the failed job to the released hold.
- [ ] 3.6 Show a failing test on main for each scenario, run `make check` and obtain independent security review. Keep runner applies disabled until the recovery path passes.
