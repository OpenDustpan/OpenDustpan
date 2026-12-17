## Context

The launcher parses "--name value" pairs. It has one HTTP transport to the server. The job proxy dials each upstream itself with `http.Transport.DialTLSContext`, and ends the TLS of each step connection with `tls.Server`.

## Decisions

- The two flags take a value, because the parser of the launcher reads pairs. `--allow-tls12` takes `true` or `false`. Each other value is a usage error.
- `--tls12-destinations` takes a comma-separated list. The launcher gives the list to `tlspolicy.New`. An error from `New` stops the launcher with the exit code 64.
- The key of the server is `net.JoinHostPort` of the URL host and its port, 443 when the URL has none.
- The key of an upstream is `net.JoinHostPort(rule.Host, strconv.Itoa(rule.Port))`.
- The job proxy wraps a handshake error with the NEW function `tlspolicy.WrapHandshake` inside its dial error, so the record names the key and the flag.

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
| `launcher.Args.AllowTLS12 bool` | NEW field. Flag `--allow-tls12`, values `true` or `false`. |
| `launcher.Args.TLS12Destinations []string` | NEW field. Flag `--tls12-destinations`, a comma-separated list. |
| `newTransport(base string, p tlspolicy.Policy)` in `cmd/dustpan-launcher` | CHANGED: NEW parameter `p`. |
| `proxy.Config.TLS` | NEW field, type `tlspolicy.Policy`. |
| `runnerproxysvc.Config.TLS` | NEW field, type `tlspolicy.Policy`. |
| Usage error | `--tls12-destinations: <rule>`, exit code 64. |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| flag parse | `--allow-tls12` takes only `true` or `false`. A bad key stops the launcher. | `TestParseTLSFlags`: `yes`, an empty value, `*.corp.example:443`, `10.0.0.0/8`, a key with no port. Each gives an error that wraps `launcher.ErrUsage`. |
| server transport | `MinVersion` from the policy for the server `host:port`. | `TestTransportUsesPolicy`: a TLS 1.2-only server, zero policy, the call fails with `tlspolicy.ErrVersionRefused`. With a key, it passes. |
| proxy upstream | `MinVersion` from the policy for the rule `host:port`. | `TestUpstreamTLSUsesPolicy`: zero policy and a TLS 1.2-only upstream, the dial fails, and the record names the key. A key for another port does not help. |
| proxy listener | `MinVersion` from `Listener()`. | `TestEndTLSUsesListener`: a step client with the maximum version TLS 1.2 and a destination key for the host. The handshake fails. With the setting for all connections, it passes. |
| launcher TLS dial | The TLS dial takes the minimum from the dial address, so the key of the server does not apply to an HTTPS proxy. | `TestServerKeyDoesNotLowerTheProxy`: an HTTPS proxy that speaks only TLS 1.2, with and without the key of the server, refused with the proxy address. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| start | A flag value is not valid. | The person fixes the flag. | The launcher stops with the exit code 64. No session opens. |
| server call | The server speaks only TLS 1.2. | The person adds the key. | The launcher stops before it runs a step. |
| proxy dial | An upstream speaks only TLS 1.2. | The person adds the key and starts the phase again. | The step gets a proxy error. The proxy writes its record. |
