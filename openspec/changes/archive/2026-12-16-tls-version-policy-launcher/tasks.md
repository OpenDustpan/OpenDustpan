## 0. Check against the code first

- [x] 0.1 Check the code first. Read each fact of "What main lacks" and run its proof command. Make sure that the core change put the policy in the NEW package `pkg/tlspolicy`. The launcher rule of `.golangci.yml` allows only an import from outside `internal/`. If it is not there, stop and report. Check: the pull request body lists the differences between this text and the code.

## 1. Failing tests

Each security test below sends hostile input to one layer, as if the other layers failed (ADR 250). Each guard has a mutant: remove the guard and the named test fails. The pull request body lists each mutant and the test that kills it. The pull request holds security code and gets the Opus security review (rev2) on the exact head before it is queued. A new push needs a new verdict.

- [x] 1.1 SECURITY. Write the flag tests in the NEW file `pkg/launcher/tls_flags_test.go`. Rows:
  - No flag. Result: zero values.
  - The boolean flag with true and with false.
  - The boolean flag with yes. Result: usage error.
  - The list with two keys.
  - A wildcard. Result: usage error.
  - A CIDR range. Result: usage error.
  - A key with no port. Result: usage error.
  Each usage error comes from the constructor of the core change and names the flag. Also check that the command function renders the two flags and that a parse of the result gives the same arguments. Check: the rows fail on main, because `rg -n 'tls12' pkg/launcher/launcher.go` prints nothing. Mutant: the check of the boolean value removed (the yes row fails).
- [x] 1.2 SECURITY. Write `TestTransportUsesPolicy` in the NEW file `cmd/dustpan-launcher/tls_policy_test.go`. A test server with the maximum version TLS 1.2. The zero policy gives an error with the version sentinel of the core change. A key for the server host and port passes. Check: the refusal row fails on main, because `cmd/dustpan-launcher/transport.go:57` sets TLS 1.2. Mutant: the version from the policy replaced with TLS 1.2.
- [x] 1.3 SECURITY. Write the job proxy tests in the NEW file `pkg/launcher/proxy/tls_policy_test.go`. Upstream rows:
  - The zero policy and a TLS 1.2 upstream. Result: refused, and the record names the host, the port and the flag.
  - A key for the rule. Result: passes.
  - A key for another port. Result: refused.
  Listener rows:
  - A step client with the maximum version TLS 1.2 and a destination key for the host. Result: refused.
  - The same with the setting for all connections. Result: passes.
  Check: the refusal rows fail on main. Mutant 1: the upstream version from the policy replaced with TLS 1.2. Mutant 2: the listener version replaced with the upstream version.

## 2. Implementation

- [x] 2.1 SECURITY. In `pkg/launcher/launcher.go`, add the NEW fields `AllowTLS12` and `TLS12Destinations` to the arguments. Add the two flags to the known flags. Parse them in the run arguments. Render them in the command function. Set the new fields in the literals of `pkg/launcher/launcher_test.go` and `cmd/dustpan-launcher/stepstate_test.go`. Check: the tests of task 1.1 pass.
- [x] 2.2 SECURITY. In `cmd/dustpan-launcher/main.go`, build the policy from the arguments with the constructor of the core change. On an error, log it and exit with the usage code. Pass the policy to the transport. In `cmd/dustpan-launcher/transport.go`, set the minimum version from the policy for the server host and port, with the default port 443. Wrap a handshake error with the wrap function of the core change and the flag name. Pass a policy to each call of the transport function in `cmd/dustpan-launcher/transport_test.go`. Check: the test of task 1.2 passes.
- [x] 2.3 SECURITY. In `pkg/launcher/proxy/proxy.go`, add the NEW field `TLS` to the proxy configuration. In `pkg/launcher/proxy/forward.go`, set the upstream minimum version from the policy for the host and port of the rule. Wrap the handshake error inside the dial error. In `pkg/launcher/proxy/conn.go`, set the minimum version of the ended TLS from the listener value of the policy. Set the field in `pkg/launcher/proxy/helpers_test.go`. Check: the tests of task 1.3 pass.
- [x] 2.4 In `internal/runnerproxysvc/proxy.go`, add the NEW field `TLS` to the service configuration and pass it to the proxy configuration. Set the field in the literal of the service configuration in `internal/runnerproxysvc/coordinator.go`. Set the field in the test literals `internal/runnerproxysvc/optin_test.go`, `internal/runnerproxysvc/dial_test.go`, `internal/runnerproxysvc/identity_test.go`, `internal/runnerproxysvc/helpers_test.go` and `internal/runnerproxysvc/assignment_test.go`. Check: `go test ./internal/runnerproxysvc/` passes.
- [x] 2.5 In `docs/reference/launcher.md`, add the two flags to the table of the mode run. Give the default and the key form. Link the reference page `docs/reference/tls.md` (NEW in the change tls-version-policy-core). Add the launcher and the job proxy to the list of covered connections on that page. Check: `make docs-lint` passes.
- [x] 2.6 Run the fast checks of the change with `make test-changed`. It covers `pkg/launcher/proxy/forward.go` and the other files of this change. Check: it passes. `golangci-lint run ./pkg/launcher/...` reports nothing. The pull request body lists each mutant and the test that kills it.
- [x] 2.7 SECURITY. In `cmd/dustpan-launcher/transport.go`, dial TLS in `DialTLSContext` with the minimum of the dial address, so a key for the server never lowers the minimum of the connection to an HTTPS proxy. The configuration of the server after a CONNECT keeps the minimum of the server key. Write the regression test `TestServerKeyDoesNotLowerTheProxy` with an HTTPS proxy that speaks only TLS 1.2. Say in `docs/reference/launcher.md` that the key of the server does not change the proxy connection. Check: the test fails when the TLS dial is removed.
