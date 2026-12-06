---
version: 3
---

## Why

ADR 129 (accepted 2026-10-18, owner) decision 24 says the secret filter is always on. A model may repeat a secret that it saw in a prompt or a tool result, and the run record would then hold it. The older `MaskText` of main masks known revealed values only. It has no filter for secret-like text and no check for the value of a secret item. This is security code, so it is its own change with its own corpus.

## What Changes

- `agent.SecretFilter`: an immutable value made from the values of the secret items of the connection and the pattern list of the binary. `Filter(string) (string, int)` answers the text and the number of removed values (decision 24).
- The pattern list of the binary: prefixes of known token forms, PEM blocks, JWT, `Authorization` values and `password=` pairs. No rule on entropy alone.
- The test corpus: secrets that the filter must remove, and IDs and hashes from state checks that it must keep.
- `agent.FilterModel(m Model, f SecretFilter) Model`: a wrapper of the model port. It filters the prompt of a person and each tool result before they reach the model, and each model answer (text and tool call arguments) before the caller gets it. The filter has no off switch: no option, flag or field. The probe calls `Filter` on each error text that it builds.
- The replacement text `[removed: secret-like text]`.
- The value check of decision 11: `agent.CheckNoSecretValue` refuses a field of the document that holds the value of a secret item, and names the field. The connect route of the change `agent-connect-route` calls it.

## Moved out (PM, 2026-12-06, provisional)

A driver rehearsal on main found that main cannot hold three tasks of the first version of this change. Evidence on `origin/main`:

- `git grep -n -E 'func \([a-zA-Z]+ \*?[A-Za-z]+\) Model\(ctx' origin/main -- internal cmd pkg` finds only `internal/agent/loop_test.go:55` (a test handler). No production type implements `TurnHandler.Model` (`internal/agent/loop.go:106`), so the loop has no place where it gets its model.
- `UsageRecord` and `TurnRecord` in `internal/agent/store.go` hold no count field, and no code writes a model step record.
- `PartKind` in `internal/agent/model.go` has only `text`, `tool-call` and `tool-result`: main has no reasoning part and no opaque part.

So this change keeps the filter, `FilterModel` and `CheckNoSecretValue` with their tests. The reasoning and opaque part cases move to the change `agent-model-adapters`, which adds those part kinds (lead, 2026-12-06). The wiring into the loop, the count in the run record and the e2e canary step move to issue #4829, for the future change that builds the model step of the agent loop. No change in `openspec/changes/` builds that step today. Section 5 of `tasks.md` holds the moved tasks and the moved requirements with their words.

## Out of scope

- The adapters, the opaque part and the HMAC key: the change `agent-model-adapters`.
- The document and the secret items: the change `agent-connection-document-and-secrets`.
- The probe: the change `agent-connection-probe`. It calls the filter on a failure text that it builds.
- A filter for other output (logs, audit): they never hold a value by rule, and each has its own test.
- The items of section 5 of `tasks.md` (Moved out): issue #4829 and the change `agent-model-adapters`.
- The route answer to a secret value in a document field: the change `agent-connect-route` (its requirement "The route refuses a secret value in the document").

## Depends on

- `agent-connection-document-and-secrets` (`SecretItems.Open`, `ConnectionSpec`): on main, archived as `openspec/changes/archive/2026-12-05-agent-connection-document-and-secrets`.
- Main: the model port of ADR 121, `internal/agent/mask.go`.

## Usability

Not reachable by a user until the future change that builds the model step of the agent loop wires `FilterModel` (section 5 of `tasks.md`). Main has no implementation of `TurnHandler.Model`, so this change ships the filter with its unit tests only.

When the model step is wired, the administrator sees `[removed: secret-like text]` in a transcript where a model repeated a secret, and the count of removals in the run record. No setting turns the filter off. The docs page of this change lists the pattern forms and the marker, so an administrator knows what the filter removes.

## What main already does

- `internal/agent/mask.go`: `MaskText` and `RevealedMarker`. No `SecretFilter`, no pattern list.

## ADR check

- ADR 129 decision 24 (owner, 2026-10-18): the filter, its pattern list and "no off switch". Decision 11: the value check. This change builds both and changes none of their words.
- ADR 129 decision 24 also says: "The run answer tells the person how many values the filter removed". It also says that the filter runs "on each answer of the model, before the model step records it: the text, the arguments of each tool call, and the readable copy of each reasoning part". This change does not remove these words. It moves their delivery to the change that builds the model step (section 5 of `tasks.md`). Main has no model step, no count field and no reasoning part. `Filter` answers the count, so that change has the number to record. Changed by: ADR 210, for the route paths and action names only. Current rule in `docs/adr/INDEX.md`: "this ADR, with ADR 210".
- ADR 250 and ADR 364: layers table in design.md, no new lint rule.

## Open questions

none
