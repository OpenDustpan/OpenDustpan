## 1. The calls to the server (one pull request)

- [x] 1.1 SECURITY. Let a tunnel to the server go on in `pkg/launcher/proxy` when the buffer is full or a sink refused the records, and count it. Check: `go test ./pkg/launcher/proxy ./internal/runnerproxysvc -run 'TestOnlyTheServerPassesWithNoRecord|TestTheEndOfThePhaseWins|TestFinalErrorStopsEachRequest|TestRefusedRecordsStopTheJob'`, and a test that fails for each guard that is removed.
- [x] 1.2 Name the missing requests in the audit entry of the end of the phase. Check: `go test ./internal/store/sqlite -run TestRecorderConformance -timeout 60m`.
- [x] 1.3 Update `docs/guides/job-proxy-records.md`. Check: `make docs-lint` passes.
- [ ] 1.4 Write the ADR that changes ADR 330 decision 10, after the project owner agreed. Check: `make adr-index` passes.
- [ ] 1.5 Run `make check`. Confirmed by: CI.
