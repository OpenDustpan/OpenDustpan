# Tasks

Each scenario of the delta spec names its test. Write the test first, and show its failure on `main` in the pull request.

## 1. Domain

- [ ] 1.1 `pkg/backup/restore_comparison.go`: `LiveComparison`, its constructors and the list of kinds. Check: `TestLiveComparisonRefusesHostileValues` has a row for a negative count, an unknown kind, a double kind and `no-live-data` with kinds. Each row fails when its guard is removed.
- [ ] 1.2 `pkg/ipallow`: `List.Overlaps`, `List.AllowsBeyond` and `AfterRestore`. Check: `TestListOverlaps` and `TestAllowsBeyond` (IPv4, IPv6, one address, the range of all addresses, two empty lists, and two lists with the same ranges and another text) and `TestAfterRestore` (lock on, lock off, no lock).
- [ ] 1.3 `pkg/backup`: the one function that selects the allowlist warning. Check: `TestAllowlistWarning` has each row of the table in the design, and an unknown address.

## 2. Stores

- [ ] 2.1 `internal/store/restorecompare`: the kinds with their conditions, and the one read. Check: `TestEachKindHasACase` fails when a kind has no conformance case.
- [ ] 2.2 `pkg/store/storetest`: one case for each kind with an ended, a changed and an equal record, and the case "no live data". Check: the cases pass on SQLite and PostgreSQL. `TestMissingComparisonArea` expects `backup.ErrCorrupt` on both stores.
- [ ] 2.3 Implement `CompareStaged` in both stores at the end of staging. Check that the call changes neither live nor staged rows.
- [ ] 2.4 Recount in the swap transaction before preservation. `TestComparisonAtSwap` verifies that a token revoked during maintenance stays revoked and counts once. `TestRetainedStops` checks a surviving freeze and a lock on a removed object. `TestCollectionMismatch` checks both access modes and the restricted repair list on both stores.
- [ ] 2.5 Limit list reads. `TestOversizedList` skips a 10 MB backup value and checks that a valid live list causes no lockout warning. Remove the bound to see the failure. `TestInvalidListDenied` reads the denied entry for an invalid list write.
- [ ] 2.6 The kinds and the table of ended records agree. Check: a test fails when a record that has no carry step has no kind and no reason for that.
- [ ] 2.7 The IP allowlists of the installation, the namespaces and the tokens. Check: one conformance case for each scope and each direction, one with the same ranges in another text, one where a restore that keeps the access tables has no line for tokens, one with an empty list of a namespace (all addresses), and one with an empty list of the installation (no address).

## 3. Service, API and CLI

- [ ] 3.1 The input of the restore holds the client address. Check: `TestReadRestoreInputRefusesABadAddress`.
- [ ] 3.2 `DevStripReport.Comparison`, the warnings and the audit entry. Check: `TestRestoreReportsTheComparison` for a restore, a check-only restore and a restore that failed after its swap. The audit entry holds no name.
- [ ] 3.3 The field `comparison` of the answer. Check: the golden file of the API description, `make clients-check`, and a case that a stored kind outside the list gives an error and no text.
- [ ] 3.4 A caller without `server:restore` gets 403 and no count. Check: the case reads the audit entry with the outcome `denied`.
- [ ] 3.5 The output of `opendustpan restore`. Check: `TestRestorePrintsTheComparison` proves that the lines of the check come before the end of the restore.

## 4. User path

- [ ] 4.1 e2e on both databases: the four cases of the local commit 8278ecc107effe8d187d9f218f478333efc45fad (sharing rule, trigger, release, collection), each with its count in the check-only answer and in the final answer.
- [ ] 4.2 Run `TestLiveAllowlistSurvivesRestore` on both stores with disjoint lists. Verify the range counts, no lockout warning and continued access for the live caller. A backup-only address remains denied.
- [ ] 4.3 `docs/guides/backup-restore-upgrade.md`: what each count means, which list to compare, the IP allowlist, and the permission that shows its addresses. The section "Check the triggers and the sharing rules after a restore" uses the counts. `docs/guides/ip-allowlists.md` links to it. Check: `make docs-lint` and a test that runs each command of the section.
- [ ] 4.4 Measure the read with 100,000 records of the largest kind on both databases. Check: the pull request has the two times.
- [ ] 4.5 The round trip budget of a restore. Check: `go test -run RoundTrips ./internal/servertest`.
- [ ] 4.6 `GLOSSARY.md`: the term "Comparison with the live data", with its _Avoid_ line. Check: `make docs-lint`.
- [ ] 4.7 An issue in `OpenDustpan/console` for the view of `comparison`. Check: the pull request links it.
- [ ] 4.8 Usability check: a person who has only the guide finds the shut-off trigger and the IP allowlist warning before the restore.
- [ ] 4.9 `make check` passes. Confirmed by: CI.
