## 0. Confirm against the code first

- [x] 0.1 Confirm there is no `SecretFilter`: `rg -n 'SecretFilter|RemovedMarker' internal pkg cmd`.
- [x] 0.2 Read `internal/agent/mask.go` and note what `MaskText` does. Decide in the pull request what stays of it.
- [x] 0.3 Confirm the change `agent-connection-document-and-secrets` is on main (`ConnectionSpec`). Not blocked: main archived it as `openspec/changes/archive/2026-12-05-agent-connection-document-and-secrets`. Check: `rg -n 'type ConnectionSpec' internal/agent` finds one line.
- [x] 0.4 Read ADR 129 decisions 11 and 24 and note any change since the spec.

## 1. Failing tests first

- [x] 1.1 A corpus of secrets (prefixes, PEM, JWT, `Authorization`, `password=`) that the filter removes, and a corpus of IDs and hashes from state checks that it keeps.
- [x] 1.2 The table tests of the layers table: canary in text, in tool call arguments, in a prompt, in a tool result. `FilterModel` runs against a fake model. Add the cases `TestFilter_CanaryInReasoning` (a canary in the readable copy of a reasoning part becomes `[removed: secret-like text]`) and `TestFilter_OpaqueUnchanged` (a canary in an opaque part: the part is unchanged and no readable record holds the canary) when `agent-model-adapters` is on main (lead, 2026-12-08).
- [x] 1.3 The tests of the limits: a text above 4 MiB, a hostile text for the pattern scan, the no-off-switch test.
- [x] 1.4 `TestCheckNoSecretValue_Table`.
- [x] 1.5 For each guard of the layers table, a test that fails when the guard is removed. Check: remove the guard, see the test fail, put the guard back.

## 2. Build

- [x] 2.1 `internal/agent/filter.go`: the type, the pattern list, `FilterModel`, `CheckNoSecretValue`.

## 3. Side effects

- [x] 3.1 Confirm that this change edits no schema file and no generated file: `git diff --name-only origin/main...HEAD` lists no file under `internal/store/` and `internal/db/`.
- [x] 3.2 The docs page `docs/guides/agent-secret-filter.md`: the forms that the filter removes and the marker. The page has no commands.

## 4. Definition of done

- [ ] 4.2 Usability check: an administrator sees why a text has the marker, from the docs page only.
- [ ] 4.3 `make check` passes with zero findings. Paste the output into the pull request.

## 5. Moved out (PM, 2026-12-06, provisional)

These items are not tasks of this change. Main cannot hold them: no production type implements `TurnHandler.Model` (`internal/agent/loop.go:106`), `UsageRecord` and `TurnRecord` in `internal/agent/store.go` have no count field. Tasks 2.2, 2.3 and 4.1 are work for the future change that builds the model step of the agent loop (issue #4829). No change in `openspec/changes/` builds that step today. That change copies these words into its own tasks and spec delta.

Moved tasks (first version numbers):

- [ ] 5.1 Former task 2.2 (issue #4829) Wire `FilterModel` where the loop gets its model. Keep `MaskText` for the revealed values until the pull request shows it is not needed.
- [ ] 5.2 Former task 2.3 (issue #4829) The count of removals in the run record (the schema file of each dialect), and `make generate` for that schema change.
- [ ] 5.3 Former task 4.1 (issue #4829) e2e step: a fake model answers a canary secret; the transcript holds the marker and the count.

Moved requirement words (first version of `specs/secret-filter/spec.md`, issue #4829):

- "`agent.SecretFilter` SHALL remove secret-like text from the prompt of a person, each tool result, each model answer and each failure text of a probe." Scenario "A canary in an answer": WHEN a model answer holds the exact value of a secret item of the connection, THEN the transcript holds `[removed: secret-like text]` and the run record holds the count of removals.
- Scenario "A very large text": WHEN a model answer is above 4 MiB, THEN the transcript holds the marker only.

## 6. Integration gaps outside this change

- [ ] 6.1 Check the document in the connect route before a write. Test the refusal and the audit entry there.
- [ ] 6.2 Filter failure text in the probe.
- [ ] 6.3 At the model step, check current authority and the connection version before dispatch. Account for secret rotation between the filter snapshot and the adapter read. Keep the one-call reveal exception and mask the record.
- [ ] 6.4 Verify that the transcript stores only the size and format of an opaque part and filters any readable copy.
