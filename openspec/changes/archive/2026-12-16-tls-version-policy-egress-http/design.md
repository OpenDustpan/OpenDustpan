## Context

The egress HTTP client is the one HTTP client for outgoing calls of the server. `http.Transport` has one `http.Transport.TLSClientConfig` for all hosts. It has no hook that sets the version for one host. So the client dials TLS itself with `http.Transport.DialTLSContext`.

## Decisions

- `ClientWith` sets `http.Transport.DialTLSContext` on its transport. The function dials through the guarded dialer, then runs `tls.Client` with `tls.Config.MinVersion` from `o.TLS.MinVersionFor(addr)`. `addr` is the `host:port` that the transport gives, from the request URL.
- The TLS dial sets `tls.Config.NextProtos` to `h2` and `http/1.1`, so HTTP/2 still works.
- The structure: `Client` and `NewSender` take the policy as a parameter. The compiler stops a caller that does not pass one. `exhaustruct_v5` stops an `Options` literal that does not name `TLS`.
- The zero `Policy` gives TLS 1.3. A test helper that passes the zero value gets the strict default.

### Numbered decisions

1. The TLS policy goes to each egress caller as an explicit field of its `Config` type. There is no package variable and no global default. The NEW field is `TLS tlspolicy.Policy` in each of these types:
   - `egresshttp.Options` (`internal/egress/egresshttp/egresshttp.go`), from the preflight.
   - `trustkeys.Config` (`internal/trustkeys/trustkeys.go`).
   - `casauth.Config` (`internal/casauth/casauth.go`).
   - `github.Config` (`pkg/forge/github/github.go`).
   - `sinkConfig` (`cmd/opendustpan/auditsinks.go`) carries it in its `options egresshttp.Options` field. `sinkEnv` (`cmd/opendustpan/logsinks.go`) gets the NEW field `tls tlspolicy.Policy`.
   Each constructor copies the field into the `egresshttp.Options` that it gives to `ClientWith`. `exhaustruct` stops a literal of these types that does not name the field. (lead-approved 2026-12-07)
2. Where the caller sets the field. The policy is built one time in `cmd/opendustpan` from the serve flags (`--allow-tls12`, `--tls12-destinations`), by the start check of the change `tls-version-policy-core`. The `cmd/opendustpan` call sites set it directly:
   - `cmd/opendustpan/main.go:1092`: `openAuditSinks(f.auditSinks, blobs, os.LookupEnv, f.auditSinkRanges)` gets the NEW parameter `tls tlspolicy.Policy`. It passes it to `auditSinkConfig` (`cmd/opendustpan/auditsinks.go:106`), which sets `options: egresshttp.Options{..., TLS: tls}`.
   - `cmd/opendustpan/main.go:1776` (`appLogFor`): the `sinkEnv{lookup: ..., ranges: ...}` literal sets `tls`. `cmd/opendustpan/logsinks.go:137` sets `options: egresshttp.Options{..., TLS: env.tls}`.
   - `cmd/opendustpan/dev.go:269` and `cmd/opendustpan/devreset.go:133`: the `sinkEnv` literal sets the zero `tlspolicy.Policy` (TLS 1.3), because these commands have no TLS flag.
   - The option `dustpan.WithTLSPolicy` of the core change carries the same policy into `pkg/dustpan`. The `trustkeys.Config` literal (`pkg/dustpan/trustrules.go:192`) and the `github.Config` literal (`pkg/dustpan/githost.go:230`) are in `pkg/dustpan`, not in `cmd/opendustpan`. `pkg/dustpan` sets their field `TLS` from the value of that option. It passes the same value to `egresshttp.Client` (`pkg/dustpan/issuer.go:84`), `webhook.New` and `chat.NewSender` (`pkg/dustpan/sinks.go:65` and `:71`).
   - `casauth.Config` has no production literal on main (`git grep 'casauth\.'` outside `internal/casauth` finds no caller). Only its test literal sets the field. The change that wires the CAS method into `pkg/dustpan` sets it from the option.
   Reason: the lead option says that the caller in `cmd/opendustpan` sets each `Config`. The `trustkeys.Config` and `github.Config` literals are built in `pkg/dustpan`, so `cmd/opendustpan` cannot set them without a move of that code. The value still comes from `cmd/opendustpan` only, through one explicit option, with no global. (lead-approved 2026-12-07)

3. **The effective policy shows in the API.** The egress client has no default of its own: `egresshttp.Client` and `egresshttp.Options` take the policy that the start builds, and nothing else. The settings resource `GET /api/dustpan/v1/settings` (`internal/api/server/settings.go`) already shows the two settings of the core change, `tls.allowTLS12` and `tls.tls12Destinations`, with the effective value, the default and the source. So the value that the API shows is the value that each egress connection uses. This change adds no endpoint. Task 2.2a tests that the API and the behavior agree.

## Contract

The shared contract comes from the change `tls-version-policy-core`. This change uses it and does not change it:

| Item | Value |
| --- | --- |
| `tlspolicy.Policy` | The type in the NEW package `pkg/tlspolicy`, with unexported fields. Its zero value gives TLS 1.3 for every destination. |
| `tlspolicy.New(allowAll bool, destinations []string) (Policy, error)` | Refuses a wildcard, a CIDR range and a key with no port. |
| `(Policy) MinVersionFor(hostport string) uint16` | `tls.VersionTLS13`, or `tls.VersionTLS12` when `allowAll` is set or `hostport` is a key of the list. |
| `(Policy) Listener() uint16` | `tls.VersionTLS12` only when `allowAll` is set. |
| `tlspolicy.ErrVersionRefused` | The sentinel of a handshake that fails on the version. |
| `tlspolicy.ErrBadKey` | The sentinel of a key that is not valid. |
| `tlspolicy.WrapHandshake(err error, dest, setting string) error` | Wraps a version failure with `ErrVersionRefused`, the destination and the setting. Returns other errors as they are. |

Changes in this part:

| Item | Value |
| --- | --- |
| `egresshttp.Options.TLS` | NEW field, type `tlspolicy.Policy`. |
| `egresshttp.Client(r egress.Redirects, s egress.Scheme, p tlspolicy.Policy) *http.Client` | CHANGED: NEW parameter `p`. |
| `chat.NewSender(p tlspolicy.Policy, renderers []Renderer, opts ...Option) *Sender` | CHANGED: NEW first parameter. |
| `webhook.New(p tlspolicy.Policy, opts ...Option) *Sender` in `pkg/notify/webhook` | CHANGED: NEW first parameter. |
| Error text | `TLS handshake with <host:port>: TLS 1.2 is not allowed for this destination: set --tls12-destinations <host:port>` (from `tlspolicy.WrapHandshake`). |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| TLS dial | `tls.Config.MinVersion` comes from the policy for the dial address. | `TestEgressTLSRefusesTLS12ByDefault`: a TLS 1.2-only server, zero policy, the request fails with `tlspolicy.ErrVersionRefused`. |
| TLS dial | A key for one destination does not allow another. | `TestEgressTLSKeyIsExact`: key `a.test:443`, request to `b.test:443`, refused. |
| dial guard | The egress rules run before the TLS dial. | `TestEgressTLSKeyDoesNotOpenRefusedHost`: key for a host that the rules refuse, the dial is refused with `egress.ErrRefused`. |
| error | No retry with a lower version. | `TestEgressTLSNoRetry`: the test server counts one handshake for one failed request. |
| sign-in client, TLS dial | The policy transport takes the minimum for the dial address, so a provider key does not lower the minimum to an HTTPS proxy. | `TestProviderKeyDoesNotLowerTheProxy`: key for the provider, an HTTPS proxy that speaks only TLS 1.2, refused with the proxy address. |
| sign-in client, request | The policy transport selects the pool for the `host:port` of each request. | `TestSignInClientsUseThePolicy`: a TLS 1.2-only provider, refused with the zero policy and with a key of another host, the version check passes with the key and with all connections allowed. |
| sign-in client, default | A client with no transport never uses `http.DefaultTransport`. | `TestSafeClientNeverUsesTheDefaultTransport`: a nil client and a client with only a timeout, both refused by a TLS 1.2-only provider. |
| server wiring | `pkg/dustpan` passes the server policy to the configured provider and to both kinds of stored provider. | `TestSignInProvidersUseTheServerPolicy`: the key case fails when one of the three gets the zero policy. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| TLS dial | The peer speaks only TLS 1.2 and no key matches. | The operator adds the key and restarts. | No request is sent. The sender records the failure as before. |
| TLS dial | The peer speaks only TLS 1.1. | None. TLS 1.2 is the floor. | No request is sent. |
| dial guard | The rules refuse the host. | The operator changes the egress allowlist. | No connection opens. |
| sign-in discovery | The provider speaks only TLS 1.2 and no key matches. | The operator adds the key and restarts. | The sign-in with that provider fails. Other sign-in methods work. |
