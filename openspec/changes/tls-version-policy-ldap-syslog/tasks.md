## 0. Check against the code first

- [ ] 0.1 Check the code first. Read each fact of "What main lacks" and run its proof command. The facts name `internal/ldapauth/conn.go`, `pkg/logsink/syslog/syslog.go` and `cmd/opendustpan/auditsinks.go`. Check: the pull request body lists the differences between this text and the code.

## 1. Failing tests

Each security test below sends hostile input to one layer, as if the other layers failed (ADR 250). Each guard has a mutant: remove the guard and the named test fails. The pull request body lists each mutant and the test that kills it. The pull request holds security code and gets the Opus security review (rev2) on the exact head before it is queued. A new push needs a new verdict.

- [ ] 1.1 SECURITY. Write the LDAP tests in the NEW file `internal/ldapauth/tls_policy_test.go`. The old directory is a test server with the maximum version TLS 1.2. Rows:
  - Ldaps with the zero policy. Result: refused with the 503 sentinel of the method, and the log line names the address and --tls12-destinations.
  - StartTLS with the zero policy. Result: the same.
  - A key for the address. Result: passes with TLS 1.2.
  - A key for another port. Result: refused.
  - A provider URL in upper case with a lowercase key. Result: passes.
  - The setting for all connections. Result: passes.
  - A TLS 1.1 directory with the setting for all connections. Result: refused.
  Check: each refusal row fails on main, because `internal/ldapauth/conn.go:144` sets TLS 1.2. Mutant 1: the version from the policy replaced with TLS 1.2. Mutant 2: the lowercase step removed. Mutant 3: the wrap removed.
- [ ] 1.2 SECURITY. Write the syslog tests. In the NEW file `pkg/logsink/syslog/tls_default_test.go`, rows:
  - No TLS configuration and a TLS 1.2 collector. Result: the send fails.
  - A given configuration with TLS 1.0. Result: raised to TLS 1.2.
  In the NEW file `cmd/opendustpan/syslog_tls_policy_test.go`, the zero policy gives TLS 1.3. A key gives TLS 1.2 for that host and port only. Check: the default row fails on main, because `pkg/logsink/syslog/syslog.go:437` sets TLS 1.2. Mutant 1: the floor removed, and the TLS 1.0 row fails. Mutant 2: the policy lookup removed, and the key row fails.

## 2. Implementation

- [ ] 2.1 SECURITY. Add the NEW field `TLS` of type `tlspolicy.Policy` to the configuration in `internal/ldapauth/config.go`. Keep it on the method in `internal/ldapauth/method.go`. In `internal/ldapauth/conn.go`, set the minimum version of the TLS configuration from the policy for the endpoint address in lowercase. Wrap the handshake error of ldaps and of StartTLS before the method logs it. Use the wrap function of the core change and the setting name --tls12-destinations. Set the field in `pkg/dustpan/ldap.go` from the policy that the start builds. Set it in the test literals of these files:
  - `internal/ldapauth/method_test.go`.
  - `internal/signinsvc/password_ldap_test.go`.
  - `internal/api/server/passwordsignin_test.go`.
  Check: the tests of task 1.1 pass, and `go vet ./...` passes.
- [ ] 2.2 SECURITY. In `pkg/logsink/syslog/syslog.go`, use TLS 1.3 when the sink has no TLS configuration. Keep the floor of TLS 1.2 for a given configuration. Update the doc comment of the TLS configuration field. In `cmd/opendustpan/auditsinks.go`, give the syslog TLS function the policy from the egress options of the sink configuration. Set the minimum version from the policy for the host and port of the sink URL. No route: the test calls the syslog sink and the TLS function only. Check: the tests of task 1.2 pass. `go vet -tags e2e ./...` passes, because `e2e/sinks.go` builds a syslog configuration.
- [ ] 2.3 Write the NEW guide `docs/guides/allow-tls12-one-directory-server.md`. It gives the error that the operator sees and the one setting. It gives the exact key form with the default ports 636 and 389. It states the risk of TLS 1.2 and how to remove the key. Add it to `docs/commands-pending-pages.txt`, like `docs/guides/ldap-sign-in.md`. Change the TLS section of `docs/guides/ldap-sign-in.md` to say TLS 1.3 and to link the guide. Check: `make docs-lint` passes.
- [ ] 2.4 Add LDAP and syslog to the list of covered connections on the reference page `docs/reference/tls.md` (NEW in the change tls-version-policy-core). Check: `make docs-lint` passes.
- [ ] 2.5 Run the fast checks of the change with `make test-changed`. It covers `internal/ldapauth/conn.go` and the other files of this change. Check: it passes. The pull request body lists each mutant and the test that kills it.
