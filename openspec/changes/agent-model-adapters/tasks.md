## 0. Confirm against the code first

- [ ] 0.1 Confirm that `agent-connection-document-and-secrets` is on main: `rg -n 'type ConnectionSpec|func CheckModelURL' internal pkg`. BLOCKED by that change.
- [ ] 0.2 Confirm there is no `pkg/modeladapter`: `rg -n 'modeladapter' internal pkg cmd`.
- [ ] 0.3 Read ADR 129 decisions 5 to 8, 13 to 24, 27, 28 and 37 and the model port of ADR 121 in `internal/agent`. Note any change since the spec.

## 1. Failing tests first

- [ ] 1.1 Extend the suite RunModel in internal/agent/agenttest/model.go with the cases of ADR 129 decision 37: each output token field name, `choice: omit`, the conversation key in each place and at a dotted path, no end-user field, each cache mode, each entry form of the keep list of the reasoning field of the document (internal/agent/connection.go:251), an opaque part that comes back unchanged, an error event in a stream with the status 200, each form of a wait, a 402, each list of `errors`, a canary secret in an opaque part (the readable record holds size and format only).
- [ ] 1.2 Tests of the dial guard in the NEW file pkg/egress/dialguard_test.go, and of the client in the NEW files pkg/modeladapter/chatcompletions/client_test.go and pkg/modeladapter/messages/client_test.go: denied addresses, rebinding, no redirect, no proxy, timeouts, body limit.
- [ ] 1.3 Tests of the HMAC key in the NEW file internal/agent/agenttest/hmackey.go, which the adapter tests of internal/store/sqlite and internal/store/postgres run: two instances, no route.
- [ ] 1.4 For each guard of the layers table, a test that fails when the guard is removed, in the file of its layer: pkg/modeladapter/chatcompletions/client_test.go and pkg/modeladapter/messages/client_test.go (answer body, provider fields, end-user field), pkg/egress/dialguard_test.go (address, redirect, proxy) and internal/agent/agenttest/model.go (opaque part). Check: remove the guard, see the test fail, put the guard back.

## 2. Build

- [ ] 2.1 `internal/agent`: the NEW type `PartOpaque`, the NEW sentinel `ErrModelQuota` and the three stop reasons. The NEW function `NewModel` is in `pkg/dustpan` (design decision 12). Add the NEW function `OwnedPathConflict` in the NEW file pkg/modeladapter/owned.go, and make the function ParseConnectionSpec in internal/agent/connection.go call it. Its signature does not change, so its callers need no edit.
- [x] 2.1a Moved back to `agent-secret-filter` (lead, 2026-12-08). That change adds the filter, so it holds the filter cases of the reasoning part and of the opaque part. This change adds the part kinds only.
- [ ] 2.2 Add the new packages pkg/modeladapter/chatcompletions and pkg/modeladapter/messages. Both run the suite RunModel of internal/agent/agenttest/model.go against a local fake server of the format. No provider name in code: `rg -in 'openai|anthropic|azure|bedrock|gemini' pkg/modeladapter` finds nothing in code.
- [ ] 2.3 In the NEW file pkg/egress/dialguard.go: the NEW type `DialGuard` and the NEW function `NewDialGuard`. It uses the always-denied list of ADR 129 decision 25 and the hostile tests of design decision 13. The shared list of `CheckAddr` and `CheckURL` does not change. `CheckModelURL` uses the same list (design decision 15).
- [ ] 2.4 The HMAC key row in internal/store/sqlite and internal/store/postgres (the schema files internal/store/sqlite/migrations/0168_baseline.sql and internal/store/postgres/migrations/0168_baseline.sql) and its start step in a hook of the start-up in `pkg/dustpan`. The port is in `internal/agent`. The table is in the backup lists (design decision 14). The key is sealed with `secret.InstallationScope("agent-hmac-key")`, and the creation writes one audit entry only when the insert created the row (design decision 15).
- [ ] 2.5a (lead, 2026-12-08) The first-turn connection of a run (design decision 11): the fields `Format`, `ModelName` and `BaseURL` on `NewRun` and `Run` in internal/agent, and the conformance cases of `RunStore` in internal/agent/agenttest/runs.go that create a run and read the fields back. The base URL passes `egress.CheckModelURL` before the run is created. Main has no SQL adapter of `RunStore` and no run table, so there is no column, backup or codec work in this change; the adapter that stores runs holds the fields (see design decision 11). Add `Conversation RunID` to `Run`, `NewRun` and `ModelRequest`, with the conformance row of a grandchild run (design decision 15).
- [ ] 2.5b (lead, 2026-12-08) The port `ConnectionReader` in `TurnDeps` (internal/agent/loop.go): its conformance suite, an adapter over the existing connection store, and the hostile tests: an error of the reader stops the run with a recorded reason and does not continue. For each guard, check: remove the guard, see the test fail, put the guard back. Add the port `ConnectionAuditor` with its suite; an error of the auditor stops the run (design decision 15).
- [ ] 2.5 The loop in internal/agent/loop.go (StepCheck at internal/agent/loop.go:24, func TurnKind), with the fields of task 2.5a and the port of task 2.5b: the `check` step ends a run with `connection-changed` when the format, the model or the base URL changed, and writes one audit entry that names the old and the new values; the loop stops a run with `model-quota` and `model-rate-limited`.
- [ ] 2.6 The domain rule and the depguard entry for the NEW packages under pkg/modeladapter in `.golangci.yml`.

## 3. Side effects

- [ ] 3.1 `make generate` and, if the API description changes, `go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description` and `make clients-generate`. Never edit a generated file by hand.
- [ ] 3.2 Add the new file docs/guides/agent-model-formats.md: the two formats, the fields that differ between servers, three generic examples. A test runs each command of the page.

## 4. Definition of done

- [x] 4.1 Not applicable here (lead, 2026-12-06): this change does no e2e step. The e2e step of the adapters is task 4.2 of `agent-connect-route`, the test `TestAgentConnectModelFormats` in `e2e/agent_connect_test.go`: a fake server of each format serves the probe calls with a tool call through the connect route, and the probe ledger records the tokens and the cache fields. The tests of tasks 1.1 to 1.4 cover the adapters here. So the e2e step is BLOCKED by the missing route that connects a model, which the change agent-connect-route adds.
- [ ] 4.2 Usability check: an administrator who reads the page only sets `outputTokens.field` for a server that refuses `max_tokens`. The error says which field fixes it.
- [ ] 4.3 `make check` passes with zero findings. Paste the output into the pull request.
