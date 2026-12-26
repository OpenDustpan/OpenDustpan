Each task waits for the answer to Q-1 of the proposal. The tasks about the restore wait for Q-2 too. Task 2.0 also serves Q-5 of the change `key-encryption-key-rotation`: it is done after the first yes to Q-1 or Q-5, whichever comes first.

## 1. Tests first

- [ ] 1.1 Add `TestStartRefusesItemKeyOfMissingKey` in `pkg/dustpan`: a database with one item key of another key and no session key. Check: fails on main, which starts.
- [ ] 1.2 Add the conformance cases of the writer of `accepted_missing_keys` before the adapters: insert, repeat, a data key of the ID, an installation data key of the ID, a held ID, an ID with no item key, and an audit store that fails. Removal proof for each guard, and a denial entry test for each refusal.
- [ ] 1.3 Add the restore cases on both dialects: the refusal with the list and an unchanged target, the named key, one of two keys named, a held key that does not open its record, and a takeover by another instance. Each accepted restore then starts a server on the result.

- [ ] 1.4 Add `TestUnacceptableContentRefused` on both dialects, at the start and at a restore: a named key that wraps an item key with the content `state`, with an empty content or with an unknown content is refused, and no record is written (the lead asks for this test, 2026-12-22). Add the other hostile cases of the content: a seal of state under a record with `events`; a new key and a seal with the content `state` (refused until the compare exists); a backup row with no content field (`ErrCorrupt`); a content changed from `state` to `events` with correct digests and with the key held (the key does not open). Removal proof for the allowlist, for the compare of the sealer and for the label.

## 2. Build

- [ ] 2.0 Add the column `content` to both baselines and to the portable columns of a backup, the sealer with its two refusals, and the label of a key with the content `state`, in a pull request of its own before the rest. One function makes each item key (`ItemKeySealer.createItemKey` in `pkg/secret/itemsealer.go`). Its five callers give the content through `NewItemKey`: `Updates.Create` in `pkg/stack/updates.go` (`events`), `DurableRecorder.reserveFor` in `pkg/job/planparts.go` and `DurableRecorder.PutPlan` in `pkg/job/recorder.go` (`plan`), and `DurableRecorder.newLogVersion` in `pkg/job/recorder.go` and `ArtifactStores.ReplaceLog` in `pkg/job/artifactstore.go` (`job-log`). Check: the content cases of task 1.4 that need no accepted key pass, and `sqlc diff` is clean.
- [ ] 2.0a Hand over to the change that first seals state: it adds the compare with the state rows (design decision 9, layer 1), removes the refusal of `state` in the same pull request, and adds the scenario "Changed content in a backup with the key lost" with its test: `state` changed to `events` with correct digests, with the key lost and named in the request, is refused because the state row and the content disagree.
- [ ] 2.1 Add the table to both baselines in name order and to the control tables, and the writer in both adapters. Check: `sqlc diff` is clean.
- [ ] 2.2 Add the item keys to the start check and the setting of `serve`, in one pull request or one stack that merges together. Check: tasks 1.1 and 1.2 pass, and `make generate` leaves no diff in the settings reference.
- [ ] 2.3 Add the restore option through the API and the CLI. Check: task 1.3 passes.
- [ ] 2.4 Add the list route with its action declaration. Check: the route tests pass.
- [ ] 2.5 Measure the start check with 1,000,000 item keys on both dialects and put the numbers and the query plans in the pull request body.

## 3. Documentation and end to end

- [ ] 3.1 Write ADR 453 with the decision of the owner, "Changes ADR 30 decision 7" and "Changes ADR 151 decision 9", with the reverse items. Mark the parts that the lead decided as "(lead, 2026-12-22)". Check: `make adr-index` leaves no diff.
- [ ] 3.2 Replace the text in `docs/guides/backup-restore-upgrade.md` that says that no way exists yet. Check: `make docs-lint`.
- [ ] 3.3 Add an e2e step with the real binary: the refused restore, the check-only list, the accepted restore and the start after it. Check: `make e2e`.
