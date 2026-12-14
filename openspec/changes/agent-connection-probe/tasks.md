## 0. Confirm against the code first

- [ ] 0.1 Confirm the change `agent-connection-document-and-secrets` is on main: `rg -n 'ConnectionStore|PutPending' internal`. BLOCKED by that change.
- [ ] 0.2 Confirm the change `agent-model-adapters` is on main: `rg -n 'func NewModel|NewDialGuard' internal pkg`. BLOCKED by that change.
- [ ] 0.3 Confirm the durable operation runner and the token ledger on main: `rg -n 'durable|ledger' internal --type go -l`. Note the kind registration and the ledger key code.
- [ ] 0.4 Read ADR 129 decisions 29 to 31 and 33 and note any change since the spec.

## 1. Failing tests first

- [ ] 1.1 The NEW conformance suite `agenttest.ProbesSuite` in the NEW file internal/agent/agenttest/probes.go: start, get, cancel, stale version, rate limit, idempotent ledger row. The adapter tests of internal/store/sqlite and internal/store/postgres run it.
- [ ] 1.2 In the NEW file internal/agentsvc/probe_checks_test.go, a table test of the eight checks against a fake server of each format: each check passes, fails or warns by the table of decision 30. Include the model that gives no tool call in 2 attempts.
- [ ] 1.3 In the NEW file internal/agentsvc/probe_timeout_test.go, tests of the timeouts: 2 minutes, `reach` 10 seconds, the probe 10 minutes (with the fake clock).
- [ ] 1.4 In the NEW file internal/api/server/agent_probe_test.go, route tests: `TestProbeRoute_HostileDocument`, `TestProbeRoutes_Forbidden`, the 429 with `retry-after`.
- [ ] 1.5 For each guard in the layers table, a test that fails when the guard is removed, in the file of its layer: internal/agent/agenttest/probes.go (store), internal/agentsvc/probe_checks_test.go (boundary, output, use, limit, fail closed) and internal/api/server/agent_probe_test.go (route, authorization). Check: remove the guard, see the test fail, put the guard back.

## 2. Build

- [ ] 2.1 `internal/agent`: the types, the port `Probes`, the sentinels.
- [ ] 2.2 `internal/store/sqlite` and `internal/store/postgres`: probe rows, the start counter and the ledger origin `probe`, in the one schema file of each dialect (internal/store/sqlite/migrations/0168_baseline.sql and internal/store/postgres/migrations/0168_baseline.sql).
- [ ] 2.2a (lead, 2026-12-08) The ledger column `providerRequestID` (ADR 129 decisions 22): the ledger row of a call keeps the request ID of the server that `ModelResponse.RequestID` carries. The adapter already checks the value.
- [ ] 2.3 `internal/agentsvc`: the kind `agent.probe`, one step for each check, the promote step and the cancel rules. The service writes the audit entry of a probe with no store. The check `reach` calls the existing function CheckModelURL of (read only) `pkg/egress/egress.go` on the base URL of the document, resolves the host with its own context, calls the existing function CheckModelAddrs of (read only) `pkg/egress/egress.go` on the resolved addresses, checks again at connect time, and writes an audit entry for a refusal.
- [ ] 2.4 `internal/api/server`: the two routes, with the action and the object. Error codes in the NEW catalog file internal/errcode/testdata/catalog/agent-probe.txt.
- [ ] 2.5 The domain rule for the new files in `.golangci.yml`.

## 3. Side effects

- [ ] 3.1 `make generate`, then `go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`, then `make clients-generate`. Never edit a generated file by hand.
- [ ] 3.2 Add the new file docs/guides/agent-connection-probe.md: each check, its failure message and the field to change. A test runs each command of the page.

## 4. Definition of done

- [ ] 4.1 e2e step in the NEW file e2e/agent_probe_test.go, with a site administrator access token: start a probe of an inline document against a fake server with POST /api/agent/connection/probe, read each check with GET /api/agent/connection/probes/{id}, see a failure of the `tools` check name the field to change.
- [ ] 4.2 Usability check: an administrator with the page only fixes a document that the `tools` check refused.
- [ ] 4.3 `make check` passes with zero findings. Paste the output into the pull request.
