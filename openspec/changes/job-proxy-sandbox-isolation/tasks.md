## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test.

## 1. Failing tests first

- [x] 1.1 Add failing route test in NEW internal/runnerroute/route_test.go: the route value has one route to the proxy and a drop rule, and a constructor with no proxy address fails. Check: `go test ./internal/runnerroute/ -run TestRouteHasDrop -count=1` fails on main.
- [x] 1.2 Add failing probe test in NEW internal/runnerroute/probe_test.go: a direct connection that opens ends the claim with `network-not-isolated` and exit code 72. Check: `go test ./internal/runnerroute/ -run TestProbeOpenConnection -count=1` fails on main.
- [x] 1.3 Add failing refusal test in NEW internal/runnerroute/process_test.go: a unit with proxy rules on `process` isolation fails with `runner.ErrIsolation`. Add `ErrIsolation` in the NEW file pkg/runner/sandboxroute.go. Check: `go test ./internal/runnerroute/ -run TestProcessRefusesProxyRules -count=1` fails on main.

## 2. Build

- [x] 2.1 Build the route value and the probe in NEW internal/runnerroute/route.go and NEW internal/runnerroute/probe.go, with the standard library and no build tag. Check: `go test -race ./internal/runnerroute/ -count=1` passes.
- [x] 2.2 Add proxy mode to cmd/dustpan-launcher/main.go (modes at lines 59-69) that runs the job proxy as a user of its own. Check: `go test -race ./cmd/dustpan-launcher/ -run TestProxyMode -count=1` passes.
- [x] 2.3 Add a make variable `E2E_FOCUS` to Makefile (the e2e target at lines 353-354) that passes `-run` to the e2e suite. No route: the test runs the e2e suite filter only. Check: `make e2e E2E_FOCUS=job-proxy-sandbox-route` runs one scenario.
- [x] 2.4 Add e2e step in NEW e2e/job_proxy_sandbox_route_test.go that runs a job on a unit with proxy rules with the fake runner and the real launcher binary: an allowed host passes through the proxy, and a probe whose direct connection to the server opens ends the claim with `network-not-isolated` and exit code 72. The step with the real runner, in which a direct connection fails, is task 5.3. The test uses the client of task 2.6 against the existing runner protocol routes under /runner/v1 (the proxy session open path) with the runner key credential. Check: `make e2e E2E_FOCUS=job-proxy-sandbox-route` passes.

- [x] 2.5 Expose the field `Env` of `runner.SandboxSpec` (added by `job-proxy-runtime-guard`) through `ProxyEnv`, for the adapters to call in task 5.2, so the four proxy variables reach the step environment; the credential never comes from `Args`. Add the test in NEW internal/runnerroute/adapter_test.go. Check: `go test -race ./internal/runnerroute/ -run TestAdapterReadsSpecEnv -count=1` passes.
- [x] 2.6 Build the client of the runner protocol for the proxy session in NEW internal/runnerproxysvc/opener.go. It implements the `Opener` port of `job-proxy-runtime-guard`: it asks the proxy handoff token with `POST /runner/v1/claims/{operation}/proxy-handoff` (runner token, the runner key of the claim), opens the proxy session with `POST /runner/v1/proxy/session` (the proxy handoff token as the credential, and the proof), and returns a refusal of the server (`rules-not-renderable`, `claim-lost`, a bad proof) as an error that the coordinator ends the claim failed on. It never puts a credential in `Args` or in an error text. The e2e helper `ProxyHandoff` of the fake runner is the only caller of these paths on main. This is security code: NEW internal/runnerproxysvc/opener_test.go has one table of hostile cases against the real runner API handler (a handoff token of another claim, a replayed handoff token, a proof of another claim, a runner key with no claim action), and each case is refused. Check: `go test -race ./internal/runnerproxysvc/ -run TestOpener -count=1` passes.

- [ ] 2.7 Document the IP literal check in internal/runnerroute/probe.go. Keep the rule of design decision 6 that #4985 implements: `Isolated` only when the dial reaches the probe limit while `ctx` is live, or fails with `ENETUNREACH`; each other result, `ECONNREFUSED`, `EHOSTUNREACH`, a `*net.DNSError`, a host that is not an IP literal and a canceled `ctx` included, stops the launcher with `network-not-isolated` and exit code 72. This is security code: keep the table of hostile dial results in internal/runnerroute/probe_test.go, and a comment on the check of the IP literal that names it a defense-in-depth layer. Check: `go test -race ./internal/runnerroute/ -run TestProbe -count=1` passes, and fails when the rule reports `Isolated` for each dial that does not open.

## 3. Side effects (computed from main)

- [x] 3.1 Confirm that the change adds no route and no API shape, so no generated file changes. Check: `make clients-check` passes and `git diff --stat origin/main -- internal/api/apidesc/openapi.json clients/` lists no file. Confirmed by: the driver's gates.

## 4. Definition of done

- [x] 4.1 Add the page NEW docs/guides/job-proxy-sandbox.md: platform, rights, isolation kinds, and the reason `network-not-isolated`, with a test in NEW e2e/job_proxy_sandbox_docs_test.go that runs each command of the page. No route: the test runs the commands of the page only. Check: `go test -tags e2e ./e2e/ -run TestJobProxySandboxDocs -count=1` passes.
- [ ] 4.2 Run `make check`. Confirmed by: CI.

## 5. Runner repository (waits for Q1, Q2, Q3)

- [ ] 5.1 Move internal/runnerroute to NEW pkg/runner/runnerroute and the coordinator of internal/runnerproxysvc to NEW pkg/runner/proxycoord, so that `dustpan-runner` can import them. Update internal/tools/sdksurface/api.txt with its generator. Waits for Q2. Check: `make check` passes and `git grep -n 'internal/runnerroute' -- '*.go'` gives no output.
- [ ] 5.2 Follow-up in `OpenDustpan/dustpan-runner`, which a person with access files: the `gvisor` adapter (then the `firecracker` adapter, after Q3) of `runner.Sandbox` with the namespace, the one link, the one route, the drop table of "The drop mechanism", `ProxyEnv` in `Start`, and the call site of `NewCoordinator` for each pool that allows `gvisor` or `firecracker`. Waits for Q1 and Q2. Check: this change's issue links the follow-up issue.
- [ ] 5.3 Follow-up in `OpenDustpan/dustpan-runner`: an e2e step on a Linux host with `runsc` that runs a job on a unit with proxy rules with the real runner and the real launcher binary. A request to an allowed host passes through the proxy. A step that dials the server address directly, a public address, and UDP port 53 fails each time. The probe reports `Isolated`. Waits for task 5.2. Check: this change's issue links the follow-up issue.
