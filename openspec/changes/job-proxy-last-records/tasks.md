## 1. The last batch (one pull request)

- [ ] 1.1 SECURITY. Add `ProxyLog.Last`, `LateProxyRecords` and the late rules to `pkg/job`, with the cases in `pkg/job/jobtest/proxylog.go` first: in time, at the limit, after the limit, a second batch, another session, a later request time, two last batches at the same time. Check: `go test ./internal/store/sqlite -run TestRecorderConformance -timeout 60m` fails before the store has them, and passes after, on SQLite and PostgreSQL.
- [ ] 1.2 SECURITY. Add `LateProxySession` to the session port with its conformance cases: a launcher session, a retired runner, a live claim. Check: the suite passes on SQLite and PostgreSQL.
- [ ] 1.3 SECURITY. Take the late batch in `internal/api/runnerapi`, and refuse each other proxy route for an ended session. Check: a table of all proxy routes, and a test that fails for each guard that is removed.
- [ ] 1.4 Send the last batch with the missing count from `pkg/launcher/proxy` and `internal/runnerproxysvc`. Check: a test with a phase that ends while records wait.

## 2. The job shows it (the same pull request)

- [ ] 2.1 Show the completeness in the job and in the read route, regenerate the API description and the clients. Check: `make clients-check` passes.
- [ ] 2.2 Update `docs/guides/job-proxy-records.md` and the e2e step. Check: `make docs-lint` and `go test -tags e2e ./e2e/ -run TestJobProxyRecords -count=1` pass.
- [ ] 2.3 Run `make check`. Confirmed by: CI.
