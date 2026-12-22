# TLS versions

The listener of OpenDustpan uses TLS 1.3 by default. PostgreSQL, S3, LDAP, syslog and outgoing HTTP connections
also require TLS 1.3 when they use TLS. Set `--allow-tls12` to allow TLS 1.2
on these connections. TLS 1.2 is the
lowest version. No setting allows TLS 1.1 or TLS 1.0.

The server never retries a connection with TLS 1.2 by itself. A handshake that
fails on the version gives an error. The error names the listener or the
destination, and the setting that allows TLS 1.2 for it.

The guide [Allow TLS 1.2 for all connections](../guides/allow-tls12-all-connections.md)
states the risk and shows the steps.

## Settings

Both settings are static. Each one comes from a flag, a variable or the
configuration file. The database does not hold them, so the API cannot change
them. A change takes effect at the next start of the server.

| Setting | Flag | Variable | File key | Default |
| --- | --- | --- | --- | --- |
| Allow TLS 1.2 on all covered connections | `--allow-tls12` | `DUSTPAN_ALLOW_TLS12` | `tls.allowTLS12` | `false` |
| Keys of destinations for TLS 1.2 | `--tls12-destinations` | `DUSTPAN_TLS12_DESTINATIONS` | `tls.tls12Destinations` | empty |

The settings resource of the installation shows the effective value and the
source of each setting. Read it with `GET /api/dustpan/v1/settings`.

## Connections that each setting covers

| Setting | Connections |
| --- | --- |
| `--allow-tls12` | The listener, PostgreSQL, the S3 blob store, the S3 backup target, LDAP, syslog, outgoing HTTPS requests and the sign-in clients. |
| `--tls12-destinations` | The listed PostgreSQL hosts, S3 endpoints, LDAP directories, syslog collectors, HTTPS destinations and sign-in providers. A key does not change the listener. |

Each PostgreSQL host has its own key, including a fallback host.
The version policy applies only to TLS connections.
The HTTP policy covers webhooks, chat, audit and application log sinks,
issuer requests, trust keys, CAS and GitHub. Each redirect needs its own
match. A TLS exception gives no permission to reach a blocked address.

The OpenID Connect and OAuth sign-in clients use the same policy for each
request to a provider: the discovery, the key set, the token exchange and
the user information. This covers the provider of `--oidc-issuer` and the
providers that the API keeps. Add the `host:port` of a provider that speaks
only TLS 1.2, for example `--tls12-destinations idp.corp.example:443`. With an
HTTPS proxy, the key of a provider does not change the connection to the
proxy, which needs TLS 1.3 or its own key.

`opendustpan host create-temp-admin` opens the database with the same rule.
It takes `--allow-tls12` and `--tls12-destinations`, with the same variables
and file keys as `serve`. Give it the same values as the server.

### PostgreSQL transport

`serve`, `host create-temp-admin` and the SDK open a PostgreSQL database only
when each host of the URL uses `sslmode=verify-full`. Only this mode checks
the certificate chain and the host name. `sslmode=require` accepts any
certificate. `sslmode=verify-ca` accepts a certificate of any host that the
CA signed. With no `sslrootcert`, `verify-full` uses the system roots. For a
private CA, add `sslrootcert=<file>`. `sslrootcert=system` sets
`verify-full`. The check reads the configuration that the database client
parses, so the `PGSSLMODE` variable counts for a URL with no `sslmode`, and
when the URL names `sslmode` two times, the last one counts. When the
`sslrootcert` file is missing or holds no certificate, the start stops, also
with `--allow-insecure-database`.

The setting `--allow-insecure-database` (`DUSTPAN_ALLOW_INSECURE_DATABASE`,
file key `database.allowInsecureTransport`) also accepts `sslmode=verify-ca`,
`sslmode=require`, `sslmode=disable` and a Unix socket. A Unix socket never
has TLS. With the setting and such a mode, `serve` logs one warning at each
start:

```json
{"level":"WARN","msg":"the database connection has no verified TLS","mode":"disable","host":"db.example:5432","setting":"allow-insecure-database"}
```

The start audit entry holds the setting with its value and its layer. The
read-only setting `database.postgres.tlsMode` of the settings API shows the
mode: `verify-full`, `verify-ca`, `require`, `unix-socket` or `disable`. With
two or more hosts, it shows the weakest one. `opendustpan doctor` runs the
same check, and warns with the setting.

### PostgreSQL URLs that can fall back to plain text

With `sslmode=prefer` and `sslmode=allow`, the database client also tries a
connection without TLS. A URL with no `sslmode` gets `prefer`. With these
modes, a TLS handshake that fails on the version can give a plain-text
connection with no error. So `serve`, `host create-temp-admin` and the SDK
refuse these URLs and stop before they open the database, also with
`--allow-insecure-database`:

```text
invalid --database (DUSTPAN_DATABASE), set by the variable: the database URL uses sslmode prefer or has no sslmode, which can fall back to plain text.
Set sslmode=verify-full in the database URL, with sslrootcert=<file> for a private CA.
To accept a connection without verified TLS, set sslmode=disable, require or verify-ca,
and --allow-insecure-database (DUSTPAN_ALLOW_INSECURE_DATABASE).
```

Set `sslmode=verify-full` in the database URL. For a private CA, add
`sslrootcert=<file>`. The modes `verify-ca`, `require` and `disable` do not
fall back, but they do not check the server certificate, so they need
`--allow-insecure-database`.

When the URL names two or more hosts that require TLS 1.3, the database
client does not say which host refused the version. The error then names
each of these hosts. Add the key of the host that speaks only TLS 1.2.

## Launcher and job proxy

The [launcher](launcher.md) requires TLS 1.3 for calls to the server by
default. Its own `--tls12-destinations` flag allows TLS 1.2 for an exact
server address. Its `--allow-tls12` flag takes `true` or `false`.

The job proxy requires TLS 1.3 by default. It matches the host and port
of each upstream rule against the keys in its policy. A destination key
never changes the connection from a step to the proxy. Only the setting
for all connections allows TLS 1.2 on that listener.

## CLI connections

The CLI uses TLS 1.3 to connect to the server, with or without a CA file.
For a command that takes `--ca-file`, set `--allow-tls12` or
`DUSTPAN_ALLOW_TLS12=true` to allow TLS 1.2. The default is off.
The local readiness probe always requires TLS 1.3 over HTTPS.

## Destination keys

A key is an exact `host:port`. The host is a DNS name in lower case, or an IP
literal. The port is a number from 1 to 65535. An IPv6 literal is written in
brackets, for example `[2001:db8::1]:636`.

The server accepts these keys:

- `ldap.corp.example:636`
- `10.1.2.3:636`
- `[2001:db8::1]:636`

The server refuses these forms. It stops at start and names the setting and
the rule:

| Form | Example | Why it is refused |
| --- | --- | --- |
| Wildcard | `*.corp.example:636` | A key names one host. |
| CIDR range | `10.0.0.0/8` | A key names one host. |
| No port | `ldap.corp.example` | A key needs a port. |
| Port 0 or above 65535 | `ldap.corp.example:0` | The port is out of range. |
| IPv6 zone | `[fe80::1%eth0]:636` | A zone is not part of the key. |

A key is listed once. The server refuses a repeated key.

## The listener

The listener takes TLS 1.3 by default. With `--allow-tls12`, the listener also
accepts TLS 1.2. A client that offers only TLS 1.2 fails to connect when the
setting is not set.

The server writes one warn line for each handshake that fails on the version.
The line has these fields:

| Field | Value |
| --- | --- |
| `listener` | The address of the listener. |
| `client` | The address of the client. |
| `client_max_version` | The highest TLS version that the client offers. |
| `setting` | `--allow-tls12`, the setting that allows TLS 1.2 on the listener. |

## Refusals

| Case | What the server does |
| --- | --- |
| A key is not an exact `host:port`. | The start stops before the listener opens. The error names `--tls12-destinations` and `DUSTPAN_TLS12_DESTINATIONS`. |
| A client offers only TLS 1.2, and `--allow-tls12` is not set. | The handshake fails. The server writes the warn line. |
| A `PATCH` of a TLS setting through the API. | The API answers `409` with `settings.static-only`. The value does not change. |
