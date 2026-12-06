## Context

The model sees prompts and tool results. A model may put a secret into an answer or a tool call argument. The run record, the transcript and the logs would then hold it. The filter is the last layer between the model and the record. It must stop the attack with no help from the other layers.

## Decisions

1. `agent.SecretFilter` is immutable. `NewSecretFilter(values [][]byte)` copies the values. Values shorter than 8 bytes are not added to the exact list, because they match too much text. The pattern list still acts.
2. `Filter(text) (string, int)` replaces each exact value and each pattern match with `[removed: secret-like text]` and answers the count. It never answers an error: a failure to scan fails closed (decision 8).
3. The pattern list is in code and in a table in the docs. It has: known token prefixes, PEM blocks, JWT, `Authorization` and `Bearer` values, and `password=`, `secret=`, `token=` pairs. It has no entropy rule (decision 24).
4. The filter scans text and tool call arguments (the JSON strings). Main has no reasoning part and no opaque part (`PartKind` in `internal/agent/model.go`), so the cases of readable reasoning and of an opaque part move to the change `agent-model-adapters`, which adds those part kinds.
5. The wrapper is one function, `agent.FilterModel(m Model, f SecretFilter) Model`. It wraps the model, so each model answer passes the filter before the caller sees it. The same function filters the prompt and each tool result before they reach the model. The probe calls `Filter` on a failure text that it builds. This change builds the wrapper and tests it against a fake model. The call of `FilterModel` where the loop gets its model moves out, because main has no implementation of `TurnHandler.Model`.
6. `Filter` answers the count of removals as a number, and answers no part of a removed value. The write of the count into the run record moves out, because main has no count field in `UsageRecord` or `TurnRecord` and no writer of a model step record.
7. The value check (decision 11): `ParseConnectionSpec` takes no secret values, so the check is a function `agent.CheckNoSecretValue(spec ConnectionSpec, values [][]byte) error`. The connect route of the change `agent-connect-route` calls it. It refuses a field that holds a secret item value, and names the field.
8. Fail closed: if the filter cannot scan a text (the text is above 4 MiB), it answers the marker for the whole text and counts 1.
9. A scan is linear in the text length. The patterns use the RE2 engine of the standard library, so a hostile text cannot make a scan slow.

## Structure

```go
// internal/agent/filter.go
type SecretFilter struct { /* unexported */ }
func NewSecretFilter(values [][]byte) SecretFilter
func (f SecretFilter) Filter(text string) (string, int)
func FilterModel(m Model, f SecretFilter) Model
func CheckNoSecretValue(spec ConnectionSpec, values [][]byte) error
const RemovedMarker = "[removed: secret-like text]"
```

## Risks

- The filter may remove a resource ID that looks like a secret. The pattern list has no entropy rule, and a corpus of IDs and hashes from state checks keeps them.
- A secret that a model writes in pieces (one character for each line) is not matched. The record still holds only text that the model wrote; the other layers (no value in a log) stay.

## Layers (defense in depth)

| Input | Layer | Guard | Hostile test (fails when the guard is removed) |
|---|---|---|---|
| model answer text | Output | `Filter` on text and tool call arguments | `TestFilter_CanaryInAnswer`, `TestFilter_CanaryInToolArgs` |
| prompt and tool result | Output | `FilterModel` filters before the model | `TestFilterModel_PromptAndToolResult` |
| exact secret value | Output | Exact match of each secret item value | `TestFilter_ExactValue_Table` (each position, each encoding form that the list names) |
| secret-like text | Output | Pattern list | `TestFilter_Patterns_Corpus` |
| state IDs and hashes | Output | No entropy rule | `TestFilter_KeepsIDsCorpus` |
| large text | Limit | Above 4 MiB the whole text is removed | `TestFilter_OversizeFailsClosed` |
| hostile text | Limit | RE2, linear time | `TestFilter_NoSlowPath` |
| document field | Boundary | `CheckNoSecretValue` | `TestCheckNoSecretValue_Table` |
| no off switch | Structure | No option, flag or field | `TestFilter_NoOffSwitch` (reflect over exported fields and options) |

The rows for readable reasoning (`TestFilter_CanaryInReasoning`) and for an opaque part (`TestFilter_OpaqueUnchanged`) move to the change `agent-model-adapters`, which adds the part kinds that they need.

Each check that looks redundant gets the comment: "Defense in depth: the record writer and the log layer hold no value by rule; this filter stays so that a new caller cannot skip it."

## Moved out (PM, 2026-12-06, provisional)

The first three parts below move to issue #4829, for the future change that builds the model step of the agent loop. No change in `openspec/changes/` builds that step today. The fourth part moves to the change `agent-model-adapters`. Section 5 of `tasks.md` lists them.

- The call of `FilterModel` where the loop gets its model (first version of decision 5).
- The count of removals in the run record, in the schema file of each dialect (first version of decision 6).
- The e2e canary step.
- The readable reasoning case and the opaque part case (first version of decision 4), with the layer rows `TestFilter_CanaryInReasoning` and `TestFilter_OpaqueUnchanged`: the change `agent-model-adapters`, which adds the part kinds.
