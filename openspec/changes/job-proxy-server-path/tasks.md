## 1. The calls to the server (one pull request)

- [x] 1.1 SECURITY. Let only a tunnel to the exact configured OpenDustpan server host and port go on in `pkg/launcher/proxy` when the buffer is full or a sink refused the records, keep destination pinning, TLS verification and normal server authorization, deny other targets, stop at phase end, count each omission, and alert the runner operator from `internal/runnerproxysvc` when the records close missing. Check: `go test ./pkg/launcher/proxy -run 'TestOnlyTheServerTargetPassesWithNoRecord|TestOnlyTheServerPassesWithNoRecord|TestTheEndOfThePhaseWins|TestFinalErrorStopsEachRequest|TestQueueEnd'` and `go test ./internal/runnerproxysvc -run 'TestMissedServerTunnelIsLogged|TestLostRecordsAreLogged|TestRefusedRecordsStopTheJob'`, and a test that fails for each guard that is removed.
- [x] 1.2 Name the missing requests in the audit entry of the end of the phase. Check: `go test ./internal/store/sqlite -run TestRecorderConformance -timeout 60m`.
- [x] 1.3 Update `docs/guides/job-proxy-records.md`. Check: `make docs-lint` passes.
- [x] 1.4 Write ADR 485 that changes ADR 330 decision 10, as accepted by the project owner on 31 December 2026. Check: `make adr-index` passes.
- [ ] 1.5 Run `make check`. Confirmed by: CI.
