## 0. Confirm against the code first

- [x] 0.1 Confirm `agent.ConnectionStore`, `PutPending` and `Pending` on main. The pending key is `agent.ProbeRef`. The current version is the document wire version.
- [x] 0.2 Confirm `connect.NewModel` and `modeladapter.NewDialGuard` on main. The model client checks the response request ID.
- [ ] 0.3 Connect the probe executor to `agent.Probes.RecordProbeUsage`. No production caller sends `ModelResponse.Usage` and `ModelResponse.RequestID` yet. Only the test fake implements the run method `RecordUsage`. Never drop the token counts because the ledger refuses a value of the provider: the secret filter runs after the check of the adapter and can put text in the request ID that the ledger refuses, and a model label can be too long or hold a hidden character. Record an empty request ID, or the model name of the connection document, in its place. Test each case: the ledger holds the four counts.
- [x] 0.4 Check decisions 29 to 31 and 33. A pending probe uses its own ID. Only a later executor can report results or perform the final version check.

## 1. Failing tests first

- [x] 1.1 Run `agenttest.ProbesSuite` on SQLite and PostgreSQL for start, get, cancel, document identity, stale versions at start and the sliding minute.
- [ ] 1.1a `TestAgentProbeUsage` proves ledger idempotency and attribution on both SQL stores. Still open is the final version check with a connection revision that changes on each update.
- [ ] 1.2 In the NEW file internal/agentsvc/probe_checks_test.go, a table test of the eight checks against a fake server of each format: each check passes, fails or warns by the table of decision 30. Include the model that gives no tool call in 2 attempts.
- [ ] 1.3 In the NEW file internal/agentsvc/probe_timeout_test.go, tests of the timeouts: 2 minutes, `reach` 10 seconds, the probe 10 minutes (with the fake clock).
- [ ] 1.4 In the NEW file internal/api/server/agent_probe_test.go, route tests: `TestProbeRoute_HostileDocument`, `TestProbeRoutes_Forbidden`, the 429 with `retry-after`.
- [ ] 1.5 For each guard in the layers table, a test that fails when the guard is removed, in the file of its layer: internal/agent/agenttest/probes.go (store), internal/agentsvc/probe_checks_test.go (boundary, output, use, limit, fail closed) and internal/api/server/agent_probe_test.go (route, authorization). Check: remove the guard, see the test fail, put the guard back.

## 2. Build

- [x] 2.1 Add the `agent.Probes` port, result types and errors. Use the existing `ProbeRef` for the pending key and result ID.
- [x] 2.2 Store probe starts and cancellations in both baselines. Count starts in the same transaction. Leave the probe rows out of backups with the pending documents.
- [x] 2.2b Add the origin `probe` and the unique probe, check and attempt key to the production token ledger. A probe call has no run.
- [x] 2.2a (lead, 2026-12-08) The ledger column `providerRequestID` (ADR 129 decisions 22): the probe ledger row keeps the request ID supplied to the port. Task 0.3 connects the response. The adapter already checks the value.
- [ ] 2.3 `internal/agentsvc`: the kind `agent.probe`, one step for each check, the promote step and the cancel rules. The service writes the audit entry of a probe with no store. The check `reach` calls the existing function CheckModelURL of (read only) `pkg/egress/egress.go` on the base URL of the document, resolves the host with its own context, calls the existing function CheckModelAddrs of (read only) `pkg/egress/egress.go` on the resolved addresses, checks again at connect time, and writes an audit entry for a refusal.
- [ ] 2.3a Bind the pending write and operation start in one transaction. Today `PutPending` commits before `Start`. A refused start leaves the staged document in place. The inline start stores only state. The executor must seal its document separately.
- [ ] 2.4 `internal/api/server`: the two routes, with the action and the object. Error codes in the NEW catalog file internal/errcode/testdata/catalog/agent-probe.txt.
- [ ] 2.5 The domain rule for the new files in `.golangci.yml`.

## 3. Side effects

- [ ] 3.1 `make generate`, then `go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`, then `make clients-generate`. Never edit a generated file by hand.
- [ ] 3.2 Add the new file docs/guides/agent-connection-probe.md: each check, its failure message and the field to change. A test runs each command of the page.

## 4. Definition of done

- [ ] 4.1 e2e step in the NEW file e2e/agent_probe_test.go, with a site administrator access token: start a probe of an inline document against a fake server with POST /api/agent/connection/probe, read each check with GET /api/agent/connection/probes/{id}, see a failure of the `tools` check name the field to change.
- [ ] 4.2 Usability check: an administrator with the page only fixes a document that the `tools` check refused.
- [ ] 4.3 `make check` passes with zero findings. Paste the output into the pull request.
