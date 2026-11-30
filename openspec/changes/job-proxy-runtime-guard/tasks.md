## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add failing start test in NEW internal/runnerproxysvc/placement_test.go: a claim whose unit has proxy rules gets one proxy before any step starts, with the proxy address in the step environment only. Check: `go test ./internal/runnerproxysvc/ -run TestProxyStartedPerClaim -count=1` fails on main.
- [x] 1.2 Add failing opt-in test in NEW internal/runnerproxysvc/optin_test.go: unit without proxy rules runs with no proxy and unchanged routing. Check: `go test ./internal/runnerproxysvc/ -run TestNoProxyWithoutRules -count=1` fails on main.
- [x] 1.3 Add failing identity test in NEW internal/runnerproxysvc/identity_test.go: unnamed host, SNI and Host mismatch, and non-canonical path get refusal. Check: `go test ./internal/runnerproxysvc/ -run TestRequestIdentityChecks -count=1` fails on main.
- [x] 1.4 Add failing bound dial test in NEW internal/runnerproxysvc/dial_test.go: tunnel dial connects only to guard-checked address, with mixed allowed and denied addresses: the guard refuses the whole host (main has the same rule in `pkg/launcher/proxy/guard_test.go` `TestGuardMixedAnswer`). Check: `go test ./internal/runnerproxysvc/ -run TestBoundDialChecksEachAddress -count=1` fails on main.
- [x] 1.5 Add failing log test in NEW internal/runnerproxysvc/blockedlog_test.go: refused request writes blocked line with host and canonical path, fixed reason, and no secret. Check: `go test ./internal/runnerproxysvc/ -run TestBlockedLineHasHostAndPath -count=1` fails on main.

## 2. Build

- [ ] 2.1 Build the proxy library in NEW internal/runnerproxysvc/proxy.go with bound dialer, egress check (pkg/egress), tunnel rule to server host and the per-claim start, with no launcher mode and no sandbox route (both are in the change `job-proxy-sandbox-isolation`). Check: `go test -race ./internal/runnerproxysvc/ -count=1` passes.
- [ ] 2.2 Wire the coordinator start of the job proxy in NEW internal/runnerproxysvc/coordinator.go, over the `runner.Sandbox` port and the runner protocol routes under /runner/v1 with the runner key credential. The proxy session paths and the pool settings are on main (archived add-job-proxy-runner-contract). A refusal of the proxy session open (`rules-not-renderable`, `claim-lost`, a bad proof) goes to the coordinator, which gives the proxy no partial rules and ends the claim failed before any step starts (Requirements "Proxy start failure" and "Proxy rule load", Scenario "Stale proxy"). The test uses a fake `runner.Sandbox` in NEW internal/runnerproxysvc/coordinator_test.go. A real sandbox route is not in this change. Check: `go test -race ./internal/runnerproxysvc/ -run TestCoordinatorStartsProxy -count=1` passes.
- [ ] 2.3 Add tests of the loss paths in the file of task 2.2, NEW internal/runnerproxysvc/coordinator_test.go, with the fake sandbox: a proxy that fails to start, a proxy that stops mid-phase and a launcher poll that loses the tunnel each end the phase failed with no direct fallback (Requirements "Proxy start failure", "Proxy loss mid-phase" and "Launcher tunnel loss"). Check: `go test -race ./internal/runnerproxysvc/ -run 'TestProxyStartFailure|TestProxyLossMidPhase|TestLauncherTunnelLoss' -count=1` passes.
- [ ] 2.4 Add a test for Requirement "No proxy without rules" in the file of task 2.2, NEW internal/runnerproxysvc/coordinator_test.go: a unit with no proxy rules starts no proxy and leaves the sandbox spec unchanged. Check: `go test -race ./internal/runnerproxysvc/ -run TestCoordinatorNoProxyWithoutRules -count=1` passes.
- [ ] 2.5 Add a test for Requirement "Cross-claim isolation" in NEW internal/runnerproxysvc/identity_test.go, own top-level test function `TestProxyRefusesCredentialOfAnotherClaim`: with two claims, the proxy of claim B refuses the session credential of claim A, opens no upstream connection and writes the blocked line with a fixed reason. The packet-level isolation of two claims on one host is in the change `job-proxy-sandbox-isolation`. Check: `go test -race ./internal/runnerproxysvc/ -run TestProxyRefusesCredentialOfAnotherClaim -count=1` passes.

## 3. Side effects (computed from main)

- [ ] 3.1 Confirm that the change adds no route and no API shape, so no generated file changes. Check: `make clients-check` passes and `git diff --stat origin/main -- internal/api/apidesc/openapi.json clients/` lists no file. Confirmed by: the driver's gates.

## 4. Definition of done

- [x] 4.1 Declare authorization actions for proxy session paths under /runner/v1. Check: Route test lists no new public route and proxy session paths carry runner authorization actions.
- [x] 4.2 Write docs page in NEW docs/guides/job-proxy-runtime.md: when proxy runs, tunnel behavior, pool ranges and upstream proxy, blocked log line, fail-closed loss. Check: `make docs-lint` passes; the NEW test e2e/job_proxy_runtime_docs_test.go runs each command of the docs page against the e2e test server.
- [ ] 4.3 Run usability check with runner operator path from docs page alone, then full definition of done. Check: `make check` passes with zero findings. Confirmed by: CI (the agent runs the fast checks only).
