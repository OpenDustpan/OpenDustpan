## Context

The egress HTTP client is the one HTTP client for outgoing calls of the server. `http.Transport` has one `http.Transport.TLSClientConfig` for all hosts. It has no hook that sets the version for one host. So the client dials TLS itself with `http.Transport.DialTLSContext`.

## Decisions

- `ClientWith` sets `http.Transport.DialTLSContext` on its transport. The function dials through the guarded dialer, then runs `tls.Client` with `tls.Config.MinVersion` from `o.TLS.MinVersionFor(addr)`. `addr` is the `host:port` that the transport gives, from the request URL.
- The TLS dial sets `tls.Config.NextProtos` to `h2` and `http/1.1`, so HTTP/2 still works.
- The structure: `Client` and `NewSender` take the policy as a parameter. The compiler stops a caller that does not pass one. `exhaustruct_v5` stops an `Options` literal that does not name `TLS`.
- The zero `Policy` gives TLS 1.3. A test helper that passes the zero value gets the strict default.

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
| Error text | `TLS handshake with <host:port>: TLS 1.2 is not allowed for this destination: set --tls12-destinations <host:port> or --allow-tls12` (from `tlspolicy.WrapHandshake`). |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| TLS dial | `tls.Config.MinVersion` comes from the policy for the dial address. | `TestEgressTLSRefusesTLS12ByDefault`: a TLS 1.2-only server, zero policy, the request fails with `tlspolicy.ErrVersionRefused`. |
| TLS dial | A key for one destination does not allow another. | `TestEgressTLSKeyIsExact`: key `a.test:443`, request to `b.test:443`, refused. |
| dial guard | The egress rules run before the TLS dial. | `TestEgressTLSKeyDoesNotOpenRefusedHost`: key for a host that the rules refuse, the dial is refused with `egress.ErrRefused`. |
| error | No retry with a lower version. | `TestEgressTLSNoRetry`: the test server counts one handshake for one failed request. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| TLS dial | The peer speaks only TLS 1.2 and no key matches. | The operator adds the key and restarts. | No request is sent. The sender records the failure as before. |
| TLS dial | The peer speaks only TLS 1.1. | None. TLS 1.2 is the floor. | No request is sent. |
| dial guard | The rules refuse the host. | The operator changes the egress allowlist. | No connection opens. |
