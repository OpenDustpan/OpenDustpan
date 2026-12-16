## 0. Check against the code first

- [x] 0.1 Check the code first. Read each fact of "What main lacks" and run its proof command. The facts name `internal/egress/egresshttp/egresshttp.go` and `pkg/notify/chat/loopback_e2e.go`. Check: the pull request body lists the differences between this text and the code.

## 1. Failing tests

Each security test below sends hostile input to one layer, as if the other layers failed (ADR 250). Each guard has a mutant: remove the guard and the named test fails. The pull request body lists each mutant and the test that kills it. The pull request holds security code and gets the Opus security review (rev2) on the exact head before it is queued. A new push needs a new verdict.

- [x] 1.1 SECURITY. Write the tests of the TLS dial in the NEW file `internal/egress/egresshttp/tls_policy_test.go`. The old peer is a test server with the maximum version TLS 1.2. Rows:
  - The zero policy and a TLS 1.2 peer. Result: refused with the version sentinel of the core change, and the error names the host, the port and --tls12-destinations.
  - The zero policy and a TLS 1.3 peer. Result: passes.
  - A key for the peer. Result: passes with TLS 1.2.
  - A key for another host and port. Result: refused.
  - The setting for all connections. Result: passes.
  - A TLS 1.1 peer with the setting for all connections. Result: refused.
  - One handshake for each failed request. Result: no retry.
  Check: each row fails on main. `internal/egress/egresshttp/egresshttp.go:98` sets TLS 1.2 for each host. `rg -n 'tlspolicy' internal/egress --glob '*.go'` prints nothing. Mutant 1: the version from the policy replaced with TLS 1.2, and the default row fails. Mutant 2: the wrap removed, and the error row fails.
- [x] 1.2 SECURITY. Write `TestEgressTLSKeyDoesNotOpenRefusedHost` in the NEW file `internal/egress/egresshttp/tls_policy_test.go` of task 1.1. A TLS 1.2 key for a host that the egress rules refuse gives the refusal of the egress rules, and no TLS handshake starts. Check: the test fails when the TLS dial uses a plain dialer in place of the guarded dialer (mutant).

## 2. Implementation

- [x] 2.1 SECURITY. In `internal/egress/egresshttp/egresshttp.go`, use the field TLS of the options from the preflight. Set the TLS dial function of the transport. It dials through the guarded dialer. Then it starts the TLS client with the minimum version from the policy for the dial address. It uses the roots of the options and the protocols h2 and http/1.1. Wrap a handshake error with the wrap function of the core change and the setting name --tls12-destinations. Remove the TLS client configuration of the transport. Add the parameter `p tlspolicy.Policy` (NEW type of the core change) to the function `egresshttp.Client`. Check: the tests of task 1 pass.
- [x] 2.2 Pass the policy to each caller. Add the first parameter `p tlspolicy.Policy` (NEW type of the core change) to `chat.NewSender` in `pkg/notify/chat/sender.go`. Add it also to the function New in `pkg/notify/webhook/webhook.go`. In `pkg/dustpan/sinks.go` and `pkg/dustpan/issuer.go`, pass the policy that the start builds. Set the field TLS of the options from the same policy in these files:
  - `internal/trustkeys/trustkeys.go`.
  - `internal/casauth/casauth.go`.
  - `pkg/forge/github/github.go`.
  - `cmd/opendustpan/auditsinks.go` and `cmd/opendustpan/logsinks.go`.
  Add the NEW field `TLS tlspolicy.Policy` to `trustkeys.Config` (`internal/trustkeys/trustkeys.go`), `casauth.Config` (`internal/casauth/casauth.go`) and `github.Config` (`pkg/forge/github/github.go`) (design decision 1). Each constructor copies it into its `egresshttp.Options`. In `pkg/dustpan/trustrules.go:192` (the `trustkeys.Config` literal) and `pkg/dustpan/githost.go:230` (the `github.Config` literal), set the field from the value of the option `dustpan.WithTLSPolicy` of the core change (design decision 2). In `cmd/opendustpan`, set the policy that the start check builds:
  - `cmd/opendustpan/main.go:1092`: pass it to `openAuditSinks` as the NEW parameter `tls tlspolicy.Policy`. `openAuditSinks` and `auditSinkConfig` in `cmd/opendustpan/auditsinks.go` pass it on to `options: egresshttp.Options{..., TLS: tls}`.
  - `cmd/opendustpan/main.go:1776` (`appLogFor`): set the NEW field `tls` of `sinkEnv` (`cmd/opendustpan/logsinks.go`). `cmd/opendustpan/logsinks.go:137` sets `options: egresshttp.Options{..., TLS: env.tls}`.
  - `cmd/opendustpan/dev.go:269` and `cmd/opendustpan/devreset.go:133`: set `tls` of `sinkEnv` to the zero `tlspolicy.Policy`.
  - Test callers of `openAuditSinks`, `auditSinkConfig` and `sinkEnv`: `cmd/opendustpan/auditsink_ranges_test.go` (4 calls), `cmd/opendustpan/auditsinks_test.go` (4 calls), `cmd/opendustpan/secret_start_hostile_test.go` (2 calls), `cmd/opendustpan/logguard_wiring_test.go` and `cmd/opendustpan/logsinks_test.go` (2 literals).
  Set the policy in each keyed literal of these `Config` types:
  - `internal/trustkeys/trustkeys_test.go` (2 literals).
  - `internal/casauth/method_test.go`.
  - `pkg/forge/github/appbudget_internal_test.go`, `pkg/forge/github/commit_test.go`, `pkg/forge/github/conformance_test.go`, `pkg/forge/github/files_grant_test.go`, `pkg/forge/github/files_test.go`, `pkg/forge/github/github_test.go` (2 literals) and `pkg/forge/github/review_test.go`.
  Update the doc comments in `pkg/notify/ports.go` and `internal/issuerfetch/issuerfetch.go`. The callers, fakes, suites, docs and e2e files that refer to the symbols of this task are in its scope. Update each one that the compiler shows must change:
  - `pkg/notify/chat/export_internal_test.go`.
  - `pkg/notify/chat/sender_test.go`.
  - `pkg/notify/chat/sender_auth_test.go`.
  - `pkg/notify/webhook/export_internal_test.go`.
  - `pkg/notify/webhook/webhook_test.go`.
  - `internal/egress/egresshttp/egresshttp_test.go`.
  - `e2e/sinks.go`.
  Check: `go build ./...` and `go vet -tags e2e ./...` pass. `git grep -n -E 'tlspolicy\.(Default|Global)|var .*tlspolicy\.Policy' -- '*.go'` prints nothing (no global). `TestServerEgressUsesPolicy` in the NEW file `pkg/dustpan/tls_policy_egress_test.go` passes. It starts the server with a key, and a webhook to that key passes with TLS 1.2.
- [x] 2.2a The effective TLS policy shows in the API, with no hidden default. This change adds no endpoint and no setting. The egress client takes its policy only from the value that the start check of `tls-version-policy-core` builds from the settings `tls.allowTLS12` and `tls.tls12Destinations`. The settings resource `GET /api/dustpan/v1/settings` (`settingsPath` in `internal/api/server/settings.go`) shows the same two settings with their effective `value`, `default` and `source`. Add `TestEgressTLSPolicyShowsInSettings` in the NEW file `pkg/dustpan/tls_policy_egress_test.go` of task 2.2. Rows: (a) the server starts with no TLS setting: the settings answer shows `tls.allowTLS12` `false` and `tls.tls12Destinations` empty, each with the source `default`, and a webhook to a TLS 1.2 receiver fails with the version error; (b) the server starts with `--tls12-destinations` set to the `host:port` of the receiver: the settings answer shows that key with the source `flag`, and the same webhook passes with TLS 1.2. Each row compares the value that the API shows with the behavior of the egress client in the same server. Check: `go test ./pkg/dustpan -run '^TestEgressTLSPolicyShowsInSettings$' -count=1` passes, and fails when the egress client takes the zero policy in place of the value of the option `dustpan.WithTLSPolicy` (mutant).
- [x] 2.3 In `pkg/notify/chat/loopback_e2e.go`, pass the zero policy to the egress client and set the minimum version TLS 1.3 on the loopback transport. No route: the test helper builds a loopback client only. Check: `rg -n 'tls.VersionTLS12' pkg/notify/chat/loopback_e2e.go` prints nothing, and `go vet -tags e2e ./pkg/notify/chat/` passes.
- [x] 2.4 Add the egress HTTP client to the list of covered connections on the reference page `docs/reference/tls.md` (NEW in the change tls-version-policy-core). Check: `make docs-lint` passes.
- [x] 2.5 Run the fast checks of the change with `make test-changed`. It covers `internal/egress/egresshttp/egresshttp.go` and the other files of this change. Check: it passes. The pull request body lists each mutant and the test that kills it.
- [x] 2.6 SECURITY. Apply the policy to the sign-in clients. Add the field `TLS` to `oauth.Config` and `oauth.PlainConfig`, and the NEW policy transport in `internal/oauth/tlstransport.go`. `safeClient` uses it for a client with no transport. In `pkg/dustpan`, pass the server policy to `signInProvider` and `newStoredProviders`. Write `TestSignInClientsUseThePolicy`, `TestSafeClientNeverUsesTheDefaultTransport` and `TestProviderKeyDoesNotLowerTheProxy` in `internal/oauth`, and `TestSignInProvidersUseTheServerPolicy` in `pkg/dustpan`. Correct the reference page `docs/reference/tls.md`. Check: each test fails when its guard is removed: the default transport in place of the policy transport, the request address in place of the dial address, the zero policy in place of the server policy.
