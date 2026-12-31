## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file and line on the current main. The differences to the earlier version of this change are in its proposal: injection, header strip, response scan and the operation check are on main; no credential source exists; ADR 330 decides records, scan and redirects in another way than the earlier text.

## 1. The proxy log in the job (one pull request)

- [x] 1.1 SECURITY. Add `Record`, `RecordBatch` and `NewRecordBatch` in NEW pkg/jobproxy/proxyrecord/proxyrecord.go, with one table of hostile records in NEW pkg/jobproxy/proxyrecord/proxyrecord_test.go. Check: `go test -race ./pkg/jobproxy/... -count=1` passes, and a row fails when the check of its field is removed.
- [x] 1.2 Add `Phase.ProxyLogs` and the NEW port `ProxyRecorder` in NEW pkg/job/proxylog.go. Add its cases to the conformance suite in NEW pkg/job/jobtest/proxylog.go first: open two times, another session, append, repeat, other content, a wrong number, a lost claim, another namespace. Check: `go test ./internal/store/sqlite -run TestRecorderConformance -timeout 60m` fails before task 1.3.
- [x] 1.3 Implement the port in pkg/job/recorder.go and internal/store/jobstore, for both dialects. Check: the cases of task 1.2 pass on SQLite and PostgreSQL.
- [x] 1.4 Write the audit entry in the transaction that ends the phase, for each way a phase ends (success, failure, cancel, lost claim). A phase with no proxy log writes no entry. Check: the cases in pkg/job/jobtest/proxylog.go pass, and they fail when one way writes no entry.
- [x] 1.5 Cover the proxy log in the artifact sweep, the retention and the backup. Check: a test for each one keeps the chunks of a live proxy log and removes those of an expired one.

## 2. The path from the job proxy to the server (one pull request)

- [x] 2.1 SECURITY. Add the route `POST /runner/v1/proxy/session/records/{seq}` in internal/api/runnerapi/proxyroutes.go with the hostile table of the handler. The open of a proxy session opens the proxy log. Check: `go test -race ./internal/api/runnerapi/ -run TestProxyRecords -count=1` passes.
- [x] 2.2 Write the record of an allowed request at its start and at its end in pkg/launcher/proxy. The start is in the buffer before the dial. Check: `go test -race ./pkg/launcher/proxy/ -run TestRecordBeforeDial -count=1` passes, and fails when the start comes after the dial.
- [x] 2.3 Add the sink that sends batches in internal/runnerproxysvc. A CONNECT to the server starts a send and does not wait for it. Check: `go test -race ./internal/runnerproxysvc/ -run TestRecordSender -count=1` passes with a server that does not answer, answers 400, and answers the second try, and a test shows that a CONNECT to the server passes while a send has no answer.
- [x] 2.4 Make the launcher end a phase on a new connection, in pkg/launcher/session and cmd/dustpan-launcher. Check: `go test ./cmd/dustpan-launcher/ -run TestTransportNewConn -count=1` passes: a request with `NewConn` makes a new connection, over HTTP/1.1 and HTTP/2.

## 3. The read route (one pull request)

- [x] 3.1 SECURITY. Add `GET .../jobs/{job_id}/proxy-records` in NEW internal/api/jobs/proxyrecords.go with `job:read` and `job:read-logs`. Check: `go test -race ./internal/api/jobs/ -run TestProxyRecords -count=1` passes with the denial table.
- [x] 3.2 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and the clients (`make clients-generate`). Check: `make clients-check` passes.
- [x] 3.3 Add the e2e step in NEW e2e/job_proxy_records_test.go with the real server binary and the sender of the launcher: an allowed request, a refused host, a request just before the end of the phase, the read route and the audit entry. The proxy mode of the launcher binary cannot reach the test server, because the job proxy refuses each loopback address. The tests of internal/runnerproxysvc cover the way from a request to the sender. Check: `go test -tags e2e ./e2e/ -run TestJobProxyRecords -count=1` passes.
- [x] 3.4 Write NEW docs/guides/job-proxy-records.md, with a test that runs its commands. Check: `make docs-lint` passes.

## 4. Definition of done

- [ ] 4.1 Agent pre-run: a fresh agent completes the user path from the docs page alone. Record the result in the pull request body.
- [ ] 4.2 Run `make check`. Confirmed by: CI.

## 5. Restore proxy credentials (#4094)

- [x] 5.1 SECURITY. Check export declarations with synthetic profiles and reject unresolved references at all three proxy gates. Check the error, response, absence of release and single denied audit with `go test ./internal/proxysessionsvc ./internal/api/runnerapi -run ProxyExport`.
- [ ] 5.2 Integrate the attachment and job session work of open-profiles-in-runner-jobs. Pin authorized profile versions for manual, scheduled, background and retry starts. Test changed attachments, imports, revoked gates and restored rows on both stores.
- [ ] 5.3 SECURITY. Derive job-proxy from the authenticated session. Check current claim, owner, namespace, pool, phase, job, unit and attachment authority before reads and after each slow open. Test expiry, replacement, cancellation, missing rows and read errors without revealing existence.
- [ ] 5.4 Resolve only referenced fields under those pins. Test sealed secrets, providers, rotators and imports, taint, duplicate names, invalid certificates and control characters. Test no dual delivery or launcher access in either direction.
- [ ] 5.4a SECURITY. Before enabling the route, test the real consumer on both stores under ADR 484. Check direct and imported outputs/opendustpan, spoofed identifiers, wrong operation, revoked sharing and attachment grants, unprotected refs and claim loss during the open. Verify denial audit and no release.
- [ ] 5.4b Test launcher and proxy reads in both orders and concurrently across servers. Verify one state version per attempt and source, two audit entries with consumer and version, refusal on inaccessible versions, and a fresh pin on a new attempt. Keep the route disabled until the consumer exists and these tests pass.
- [ ] 5.5 Add proxy-only delivery with audited release, revalidation, expiry and cleanup. Keep values out of assignments, errors, traces and storage. Wire the proxy consumer and tool placeholders. Test all five types, isolation, operation filters, strip, redirect refusal, scan and no dial on failure. Check route policy, protocol and generated clients.
- [ ] 5.6 Run a real runner job with the real proxy and Pulumi CLI against a controlled service with synthetic credentials. Verify injection at the target, no contact on refusal, blocked job line, no canary in either consumer's other surfaces, phase records and exactly one phase audit with counts and digest. Cover retries and loss of claim. The record sender test in 3.3 does not cover this.
- [ ] 5.7 Document setup, diagnosis and verification of delivery. Repeat the end-to-end guide check and full checks before closing #4094.
