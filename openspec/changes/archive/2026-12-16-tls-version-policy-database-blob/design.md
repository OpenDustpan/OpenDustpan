## Context

`Open` of the PostgreSQL store parses the URL with the pgx pool parser (`internal/store/postgres/postgres.go:214`). pgx puts one TLS configuration on the main host and one on each fallback host. A fallback with no TLS configuration is a plain connection that the URL asks for. The S3 blob store sends each request through one `http.Client`.

## Decisions

- The store gets the policy as an option, with the zero policy as the default. So each existing caller of `Open` gets TLS 1.3 with no code change.
- `Open` sets the minimum version after it applies the options and before it opens the pool. It changes only a TLS configuration that is not nil. It does not add TLS to a plain fallback.
- The key of each host is `net.JoinHostPort` of the host in lowercase and its port.
- `Open` wraps the error of the first connection with `tlspolicy.WrapHandshake`. When one host of the URL requires TLS 1.3, the error names that host. pgx does not say which host of a URL with more hosts refused, so with two or more such hosts the error names each of them, and does not name one host as the cause.
- No silent fallback. pgx turns `sslmode=prefer`, `sslmode=allow` and a URL with no `sslmode` into a TLS attempt and a plain attempt for the same host, and goes to the plain attempt after a TLS error that is not a PostgreSQL error, also after a version refusal. So a refusal of TLS 1.2 can give a plain connection with no error. `serve`, `host create-temp-admin`, `dustpan.OpenStore` and `postgres.Open` refuse such a URL before the store opens. The check reads the parsed pgx configuration: a host that has an attempt with TLS and an attempt without TLS is refused. The text follows the requirement `postgres-tls-no-silent-fallback` of the change `postgres-tls-by-default`, without the setting `--allow-insecure-database` that this change does not add.
- `host create-temp-admin` takes `--allow-tls12` and `--tls12-destinations` and builds the policy with the same function as `serve`, so the recovery command reaches a database that `serve` reaches.
- `WithStoreTLSPolicy` takes precedence over the policy of the server, as the other store options do.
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
| `postgres.ErrTransportFallback`, `postgres.CheckNoFallback(url string) error` | NEW. The refusal of a URL that can fall back to plain text. |
| `dustpan.ErrStoreTransportFallback`, `dustpan.CheckPostgreSQLTransport(dsn string) error` | NEW. The same refusal for a caller of the SDK. |
| `host create-temp-admin --allow-tls12 --tls12-destinations` | NEW flags of the host command, with the variables and file keys of `serve`. |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| pool configuration | Each TLS configuration gets `tls.Config.MinVersion` from the policy for its own `host:port`. | `TestPoolTLSUsesPolicy`: a URL with two hosts, a key for the second host only. The first gets TLS 1.3, the second TLS 1.2. A plain fallback stays plain. |
| store open | A version failure stops `Open`. | `TestOpenRefusesTLS12ByDefault`: a TLS 1.2-only listener in front of the test database, zero policy, `Open` fails with `tlspolicy.ErrVersionRefused`. |
| S3 client of the server | The TLS dial sets `tls.Config.MinVersion` from the policy. | `TestS3ClientUsesPolicy`: a TLS 1.2-only endpoint, zero policy, the probe fails. With a key, it passes. |
| S3 package default | A nil client gets TLS 1.3. | `TestNilClientUsesTLS13`: a TLS 1.2-only endpoint, nil client, the request fails. |
| command, fallback | `serve` (`checkDatabaseFlag`) and `host create-temp-admin` refuse a URL that can fall back to plain text before the open. | `TestCommandsRefuseAFallbackDatabaseURL`, `TestHostRefusesAFallbackDatabaseURL`: no `sslmode`, `prefer`, `allow`, two hosts. |
| SDK opener, fallback | `dustpan.OpenStore` refuses the same URL before it calls the store. | `TestOpenStoreRefusesAFallbackTransport`: the error comes from the check of `OpenStore`, not from the store. |
| store open, fallback | `postgres.Open` refuses the same URL before the pool opens. | `TestOpenRefusesAFallbackTransport`: a database that accepts TLS and plain text, each fallback mode; with the check removed, the store opens. `TestCheckNoFallbackRefusesEachFallbackMode`, `TestCheckNoFallbackReadsTheParsedShape`: each mode, a shape that no URL makes, a host name with a line break, no configuration. |
| store open, error | A version refusal names the right host. | `TestHandshakeErrorNamesTheRightHost`: a key for the first of two hosts names the second; no key names both. |
| host command | `host create-temp-admin` passes the policy of its flags to the open. | `TestHostCreateTempAdminTakesTheTLSSettings`: a TLS 1.2-only database, refused with no key and with a key of another host, the version check passes with the key and with `--allow-tls12`. `TestHostRefusesBadTLSKey`. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| database open | The database speaks only TLS 1.2 and no key matches. | The operator adds the key and restarts. | The server does not start. No migration runs. |
| blob store open | The endpoint speaks only TLS 1.2. | The operator adds the key and restarts. | The server does not start. No probe object stays. |
| any | The peer speaks only TLS 1.1. | None. | The server does not start. |
| URL with `sslmode=prefer`, `sslmode=allow` or no `sslmode` | The command refuses the URL before the store opens. | The operator sets `sslmode=verify-full`, or `disable`, `require` or `verify-ca`. | The server does not start. No connection opens. |
