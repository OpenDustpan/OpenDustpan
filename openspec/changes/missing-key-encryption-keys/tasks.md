Each task waits for the answer to Q-1 of the proposal.

## 1. Tests first

- [ ] 1.1 Add `TestStartRefusesItemKeyOfMissingKey` in `pkg/dustpan`: a database with one item key of another key and no session key. Check: fails on main, which starts.
- [ ] 1.2 Add the conformance cases of the writer of `accepted_missing_keys` before the adapters: insert, repeat, a data key of the ID, an installation data key of the ID, a held ID, an ID with no item key, and an audit store that fails. Removal proof for each guard, and a denial entry test for each refusal.
- [ ] 1.3 Add the restore cases on both dialects: the refusal with the list and an unchanged target, the named key, one of two keys named, a held key that does not open its record, and a takeover by another instance. Each accepted restore then starts a server on the result.

## 2. Build

- [ ] 2.1 Add the table to both baselines in name order and to the control tables, and the writer in both adapters. Check: `sqlc diff` is clean.
- [ ] 2.2 Add the item keys to the start check and the setting of `serve`, in one pull request or one stack that merges together. Check: tasks 1.1 and 1.2 pass, and `make generate` leaves no diff in the settings reference.
- [ ] 2.3 Add the restore option through the API and the CLI. Check: task 1.3 passes.
- [ ] 2.4 Add the list route with its action declaration. Check: the route tests pass.
- [ ] 2.5 Measure the start check with 1,000,000 item keys on both dialects and put the numbers and the query plans in the pull request body.

## 3. Documentation and end to end

- [ ] 3.1 Write ADR 453 with the decision of the owner, "Changes ADR 30 decision 7" and "Changes ADR 151 decision 9", with the reverse items. Mark the parts that the lead decided as "(lead, 2026-12-22)". Check: `make adr-index` leaves no diff.
- [ ] 3.2 Replace the text in `docs/guides/backup-restore-upgrade.md` that says that no way exists yet. Check: `make docs-lint`.
- [ ] 3.3 Add an e2e step with the real binary: the refused restore, the check-only list, the accepted restore and the start after it. Check: `make e2e`.
