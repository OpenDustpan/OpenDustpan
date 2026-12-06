## Context

`Open` of the PostgreSQL store parses the URL with the pgx pool parser (`internal/store/postgres/postgres.go:214`). pgx puts one TLS configuration on the main host and one on each fallback host. A fallback with no TLS configuration is a plain connection that the URL asks for. The S3 blob store sends each request through one `http.Client`.

## Decisions

- The store gets the policy as an option, with the zero policy as the default. So each existing caller of `Open` gets TLS 1.3 with no code change.
- `Open` sets the minimum version after it applies the options and before it opens the pool. It changes only a TLS configuration that is not nil. It does not add TLS to a plain fallback.
- The key of each host is `net.JoinHostPort` of the host in lowercase and its port.
- `Open` wraps the error of the first connection with `tlspolicy.WrapHandshake` and the `host:port` of the main host.
- The server builds the S3 client with a clone of the default transport. A TLS dial sets `tls.Config.MinVersion` from the policy for the dial address. It sets `tls.Config.NextProtos` to `h2` and `http/1.1`.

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
| `postgres.WithTLSPolicy(p tlspolicy.Policy) Option` | NEW option. The default is the zero policy. |
| `s3HTTPClient(p tlspolicy.Policy) *http.Client` in `cmd/opendustpan` | NEW unexported function. |
| `s3StoreConfig.tls` in `cmd/opendustpan/main.go` | NEW unexported field, type `tlspolicy.Policy`. |
| `s3.New` and `s3.Open` with a nil client | CHANGED: a client with `tls.Config.MinVersion` set to `tls.VersionTLS13`, in place of `http.DefaultClient`. |
| Start error | `open postgres store: TLS handshake with <host:port>: ...` with the text of `tlspolicy.WrapHandshake`. |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| pool configuration | Each TLS configuration gets `tls.Config.MinVersion` from the policy for its own `host:port`. | `TestPoolTLSUsesPolicy`: a URL with two hosts, a key for the second host only. The first gets TLS 1.3, the second TLS 1.2. A plain fallback stays plain. |
| store open | A version failure stops `Open`. | `TestOpenRefusesTLS12ByDefault`: a TLS 1.2-only listener in front of the test database, zero policy, `Open` fails with `tlspolicy.ErrVersionRefused`. |
| S3 client of the server | The TLS dial sets `tls.Config.MinVersion` from the policy. | `TestS3ClientUsesPolicy`: a TLS 1.2-only endpoint, zero policy, the probe fails. With a key, it passes. |
| S3 package default | A nil client gets TLS 1.3. | `TestNilClientUsesTLS13`: a TLS 1.2-only endpoint, nil client, the request fails. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| database open | The database speaks only TLS 1.2 and no key matches. | The operator adds the key and restarts. | The server does not start. No migration runs. |
| blob store open | The endpoint speaks only TLS 1.2. | The operator adds the key and restarts. | The server does not start. No probe object stays. |
| any | The peer speaks only TLS 1.1. | None. | The server does not start. |
| URL with `sslmode=prefer` | The TLS handshake fails, and pgx connects without TLS. | Not a TLS retry. | As today. The reference page says to use `sslmode=verify-full`. |
