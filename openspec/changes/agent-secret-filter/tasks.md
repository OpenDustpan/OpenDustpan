## 0. Confirm against the code first

- [ ] 0.1 Confirm there is no `SecretFilter`: `rg -n 'SecretFilter|RemovedMarker' internal pkg cmd`.
- [ ] 0.2 Read `internal/agent/mask.go` and note what `MaskText` does. Decide in the pull request what stays of it.
- [ ] 0.3 Confirm the change `agent-connection-document-and-secrets` is on main (`ConnectionSpec`). Not blocked: main archived it as `openspec/changes/archive/2026-12-05-agent-connection-document-and-secrets`. Check: `rg -n 'type ConnectionSpec' internal/agent` finds one line.
- [ ] 0.4 Read ADR 129 decisions 11 and 24 and note any change since the spec.

## 1. Failing tests first

- [ ] 1.1 A corpus of secrets (prefixes, PEM, JWT, `Authorization`, `password=`) that the filter removes, and a corpus of IDs and hashes from state checks that it keeps.
- [ ] 1.2 The table tests of the layers table: canary in text, in tool call arguments, in a prompt, in a tool result. `FilterModel` runs against a fake model. The cases of readable reasoning and of an opaque part are in section 5.
- [ ] 1.3 The tests of the limits: a text above 4 MiB, a hostile text for the pattern scan, the no-off-switch test.
- [ ] 1.4 `TestCheckNoSecretValue_Table`.
- [ ] 1.5 For each guard of the layers table, a test that fails when the guard is removed. Check: remove the guard, see the test fail, put the guard back.

## 2. Build

- [ ] 2.1 `internal/agent/filter.go`: the type, the pattern list, `FilterModel`, `CheckNoSecretValue`.

## 3. Side effects

- [ ] 3.1 Confirm that this change edits no schema file and no generated file: `git diff --name-only origin/main` lists no file under `internal/store/` and `internal/db/`.
- [ ] 3.2 The docs page `docs/guides/agent-secret-filter.md`: the forms that the filter removes and the marker. A test runs each command of the page.

## 4. Definition of done

- [ ] 4.2 Usability check: an administrator sees why a text has the marker, from the docs page only.
- [ ] 4.3 `make check` passes with zero findings. Paste the output into the pull request.

## 5. Moved out (PM, 2026-12-06, provisional)

These items are not tasks of this change. Main cannot hold them: no production type implements `TurnHandler.Model` (`internal/agent/loop.go:106`), `UsageRecord` and `TurnRecord` in `internal/agent/store.go` have no count field. `PartKind` in `internal/agent/model.go` has no reasoning part and no opaque part. They are work for the future change that builds the model step of the agent loop. No change in `openspec/changes/` builds that step today. That change copies these words into its own tasks and spec delta.

Moved tasks (first version numbers):

- 2.2 Wire `FilterModel` where the loop gets its model. Keep `MaskText` for the revealed values until the pull request shows it is not needed.
- 2.3 The count of removals in the run record (the schema file of each dialect), and `make generate` for that schema change.
- 4.1 e2e step: a fake model answers a canary secret; the transcript holds the marker and the count.
- From 1.2 and the layers table: canary in readable reasoning (`TestFilter_CanaryInReasoning`) and in an opaque part (`TestFilter_OpaqueUnchanged`).

Moved requirement words (first version of `specs/secret-filter/spec.md`):

- "`agent.SecretFilter` SHALL remove secret-like text from the prompt of a person, each tool result, each model answer and each failure text of a probe." Scenario "A canary in an answer": WHEN a model answer holds the exact value of a secret item of the connection, THEN the transcript holds `[removed: secret-like text]` and the run record holds the count of removals.
- Requirement "The filter never changes an opaque part": "The filter SHALL NOT read or change an opaque reasoning part." Scenario "A canary in an opaque part": WHEN an opaque part holds the canary, THEN the part is unchanged and no readable record holds the canary.
- Scenario "A very large text": WHEN a model answer is above 4 MiB, THEN the transcript holds the marker only.
