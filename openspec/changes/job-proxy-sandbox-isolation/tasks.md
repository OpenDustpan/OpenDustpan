## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test.

## 1. Failing tests first

- [ ] 1.1 Add failing route test in NEW internal/runnerroute/route_test.go: the route value has one route to the proxy and a drop rule, and a constructor with no proxy address fails. Check: `go test ./internal/runnerroute/ -run TestRouteHasDrop -count=1` fails on main.
- [ ] 1.2 Add failing probe test in NEW internal/runnerroute/probe_test.go: a direct connection that opens ends the claim with `network-not-isolated` and exit code 72. Check: `go test ./internal/runnerroute/ -run TestProbeOpenConnection -count=1` fails on main.
- [ ] 1.3 Add failing refusal test in NEW internal/runnerroute/process_test.go: a unit with proxy rules on `process` isolation fails with `runner.ErrIsolation`. Add `ErrIsolation` in the NEW file pkg/runner/sandboxroute.go. Check: `go test ./internal/runnerroute/ -run TestProcessRefusesProxyRules -count=1` fails on main.

## 2. Build

- [ ] 2.1 Build the route value and the probe in NEW internal/runnerroute/route.go and NEW internal/runnerroute/probe.go, with the standard library and no build tag. Check: `go test -race ./internal/runnerroute/ -count=1` passes.
- [ ] 2.2 Add proxy mode to cmd/dustpan-launcher/main.go (modes at lines 59-69) that runs the job proxy as a user of its own. Check: `go test -race ./cmd/dustpan-launcher/ -run TestProxyMode -count=1` passes.
- [ ] 2.3 Add a make variable `E2E_FOCUS` to Makefile (the e2e target at lines 353-354) that passes `-run` to the e2e suite. No route: the test runs the e2e suite filter only. Check: `make e2e E2E_FOCUS=job-proxy-sandbox-route` runs one scenario.
- [ ] 2.4 Add e2e step in NEW e2e/job_proxy_sandbox_route_test.go that runs a job on a unit with proxy rules with the real runner and the real launcher binary: an allowed host passes and a direct connection to the server fails. The test uses the client of task 2.6 against the existing runner protocol routes under /runner/v1 (the proxy session open path) with the runner key credential. Check: `make e2e E2E_FOCUS=job-proxy-sandbox-route` passes.

- [ ] 2.5 Read the NEW field `Env` of `runner.SandboxSpec` (added by `job-proxy-runtime-guard`) in each adapter of the `runner.Sandbox` port that this change builds, so the four proxy variables reach the step environment; the credential never comes from `Args`. Add the test in NEW internal/runnerroute/adapter_test.go. Check: `go test -race ./internal/runnerroute/ -run TestAdapterReadsSpecEnv -count=1` passes.
- [ ] 2.6 Build the client of the runner protocol for the proxy session in NEW internal/runnerproxysvc/opener.go. It implements the `Opener` port of `job-proxy-runtime-guard`: it asks the proxy handoff token with `POST /runner/v1/claims/{operation}/proxy-handoff` (runner token, the runner key of the claim), opens the proxy session with `POST /runner/v1/proxy/session` (the proxy handoff token as the credential, and the proof), and returns a refusal of the server (`rules-not-renderable`, `claim-lost`, a bad proof) as an error that the coordinator ends the claim failed on. It never puts a credential in `Args` or in an error text. The e2e helper `ProxyHandoff` of the fake runner is the only caller of these paths on main. This is security code: NEW internal/runnerproxysvc/opener_test.go has one table of hostile cases against the real runner API handler (a handoff token of another claim, a replayed handoff token, a proof of another claim, a runner key with no claim action), and each case is refused. Check: `go test -race ./internal/runnerproxysvc/ -run TestOpener -count=1` passes.

## 3. Side effects (computed from main)

- [ ] 3.1 Confirm that the change adds no route and no API shape, so no generated file changes. Check: `make clients-check` passes and `git diff --stat origin/main -- internal/api/apidesc/openapi.json clients/` lists no file. Confirmed by: the driver's gates.

## 4. Definition of done

- [ ] 4.1 Add the page NEW docs/guides/job-proxy-sandbox.md: platform, rights, isolation kinds, and the reason `network-not-isolated`, with a test in NEW e2e/job_proxy_sandbox_docs_test.go that runs each command of the page. No route: the test runs the commands of the page only. Check: `go test -tags e2e ./e2e/ -run TestJobProxySandboxDocs -count=1` passes.
- [ ] 4.2 Run `make check`. Confirmed by: CI.
