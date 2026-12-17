# tls-version-policy Specification

## Purpose
Operators choose the minimum TLS version for the listener and outgoing connections. A destination exception applies only to its exact host and port and cannot change the listener.

## Requirements

### Requirement: The server allows TLS 1.2 only through an explicit setting

The server SHALL use TLS 1.3 for each TLS connection that it accepts or opens. It SHALL allow TLS 1.2 only through `--allow-tls12` for all connections, or through a `host:port` key of `--tls12-destinations` for one outgoing destination. No setting SHALL allow a version lower than TLS 1.2.

#### Scenario: Default listener
- **WHEN** the server starts with `--tls-cert` and `--tls-key` and no TLS version setting, and a client offers only TLS 1.2
- **THEN** the handshake fails, and the server log names the listener, the client address and `--allow-tls12`

#### Scenario: All connections
- **WHEN** the server starts with `--allow-tls12`, and a client offers only TLS 1.2
- **THEN** the handshake passes with TLS 1.2

#### Scenario: Destination key does not change the listener
- **WHEN** the server starts with `--tls12-destinations` that holds the `host:port` of its own listener, and a client offers only TLS 1.2
- **THEN** the handshake fails

### Requirement: The start refuses a TLS key that is not valid

The start SHALL refuse a key of `--tls12-destinations` that is a wildcard, a CIDR range, or has no port. The error SHALL name the setting and the rule, and SHALL NOT hold a value of another setting.

#### Scenario: Wildcard
- **WHEN** the server starts with `--tls12-destinations '*.corp.example:636'`
- **THEN** the server stops before it listens, and the error names `--tls12-destinations` and `DUSTPAN_TLS12_DESTINATIONS`

#### Scenario: No port
- **WHEN** the server starts with `--tls12-destinations ldap.corp.example`
- **THEN** the server stops before it listens, and the error names `--tls12-destinations`

### Requirement: The TLS version settings are static

The two TLS version settings SHALL come from a flag, a variable or the configuration file only. The settings resource SHALL show their effective values and source. A `PATCH` of a TLS version setting SHALL answer 409 with `settings.static-only`.

#### Scenario: Read
- **WHEN** the server starts with `--allow-tls12` and a person reads `tls.allowTLS12` through the settings API
- **THEN** the answer shows `true` with the source `flag`

#### Scenario: Write
- **WHEN** a person with the manage-settings action writes `tls.allowTLS12` through the settings API
- **THEN** the API answers 409 with `settings.static-only`, and the value does not change

### Requirement: The CLI uses the TLS version policy for its connection to the server

Each CLI command that calls a running server SHALL use TLS 1.3, with or without `--ca-file`. It SHALL allow TLS 1.2 only when `--allow-tls12` or `DUSTPAN_ALLOW_TLS12` is true. It SHALL NOT retry a handshake with TLS 1.2 by itself.

#### Scenario: Default with no CA file
- **WHEN** `opendustpan backup --server https://dustpan.example` runs against a server that speaks only TLS 1.2
- **THEN** the command fails, and the error names `dustpan.example:443` and `--allow-tls12`

#### Scenario: Default with a CA file
- **WHEN** `opendustpan collection list team --server https://dustpan.example --ca-file ca.pem` runs against a server that speaks only TLS 1.2
- **THEN** the command fails, and the error names `dustpan.example:443` and `--allow-tls12`

#### Scenario: Flag set
- **WHEN** `opendustpan backup --server https://dustpan.example --allow-tls12` runs against a server that speaks only TLS 1.2
- **THEN** the call uses TLS 1.2 and the command passes

#### Scenario: Value that is not valid
- **WHEN** `opendustpan backup --allow-tls12=yes` runs
- **THEN** the command stops with a usage error that names `--allow-tls12`, and no request goes out

### Requirement: The readiness probe uses TLS 1.3

The readiness probe of `opendustpan health` SHALL use TLS 1.3 when it dials the local server over TLS.

#### Scenario: Probe against a TLS 1.2 listener
- **WHEN** the probe dials a local server that speaks only TLS 1.2
- **THEN** the probe fails

### Requirement: Database connections use the TLS version policy

Each TLS connection of the PostgreSQL store SHALL use TLS 1.3. It SHALL allow TLS 1.2 only when the TLS policy allows it for the `host:port` of that host or for all connections. The store SHALL NOT add or remove TLS on a host of the URL.

#### Scenario: Default
- **WHEN** the server starts with a database URL with `sslmode=verify-full` and no TLS setting, and the database speaks only TLS 1.2
- **THEN** the start fails, and the error names the `host:port` of the database and the setting `--tls12-destinations`

#### Scenario: Key for the database
- **WHEN** the server starts with `--tls12-destinations pg.corp.example:5432` and the database URL names `pg.corp.example:5432`
- **THEN** the start passes, and the database connections use TLS 1.2

#### Scenario: Two hosts
- **WHEN** the database URL names two hosts and the key names only the second host
- **THEN** the first host needs TLS 1.3 and the second host allows TLS 1.2

#### Scenario: Version refusal with two hosts
- **WHEN** the database URL names two hosts with TLS, no key names them, and a host speaks only TLS 1.2
- **THEN** the start fails, and the error names each `host:port` that requires TLS 1.3 and the setting `--tls12-destinations`, and does not name one host as the cause

#### Scenario: Plain fallback
- **WHEN** `serve` or `host create-temp-admin` starts with a database URL with `sslmode=prefer`, `sslmode=allow` or no `sslmode`, which pgx reads as `prefer`
- **THEN** the command stops before it opens the store, with this error: "the database URL uses sslmode <mode> for host <host:port>, which can fall back to plain text. Set sslmode=verify-full in the database URL, with sslrootcert=<file> for a private CA. To accept a connection without verified TLS, set sslmode=disable, require or verify-ca"
- **AND** `dustpan.OpenStore` and `postgres.Open` refuse the same URL with `postgres.ErrTransportFallback` and open no connection

#### Scenario: Host command
- **WHEN** `host create-temp-admin` runs with `--tls12-destinations pg.corp.example:5432` and the database URL names `pg.corp.example:5432`
- **THEN** the command opens the database with TLS 1.2, with the same policy as `serve`

### Requirement: Blob store connections use the TLS version policy

Each HTTPS connection of the S3 blob store and of the S3 backup target SHALL use TLS 1.3. It SHALL allow TLS 1.2 only when the TLS policy allows it for the `host:port` of the endpoint or for all connections.

#### Scenario: Default
- **WHEN** the server starts with an `s3://` blob store on an HTTPS endpoint that speaks only TLS 1.2, and no TLS setting
- **THEN** the start fails, and the error names the `host:port` of the endpoint and the setting `--tls12-destinations`

#### Scenario: Key for the endpoint
- **WHEN** the server starts with a key for the `host:port` of the endpoint
- **THEN** the blob store uses TLS 1.2 and the start passes

#### Scenario: Package default
- **WHEN** code opens the S3 blob store with no HTTP client
- **THEN** the store uses TLS 1.3

### Requirement: TLS version of the egress HTTP client

The egress HTTP client SHALL use TLS 1.3 for each destination. It SHALL allow TLS 1.2 only when the TLS policy allows it for the `host:port` of the request or for all connections.

#### Scenario: Default
- **WHEN** the server starts with no TLS setting and sends a webhook to a receiver that speaks only TLS 1.2
- **THEN** the delivery fails, and the error names the `host:port` of the receiver and the setting `--tls12-destinations`

#### Scenario: Destination key
- **WHEN** the server starts with `--tls12-destinations hooks.example.com:443` and sends a webhook to `hooks.example.com:443`
- **THEN** the delivery uses TLS 1.2 and passes

#### Scenario: Other destination
- **WHEN** the server starts with `--tls12-destinations hooks.example.com:443` and sends a webhook to another receiver that speaks only TLS 1.2
- **THEN** the delivery fails with the version error

#### Scenario: Key for a refused host
- **WHEN** a key names a host that the egress rules refuse
- **THEN** the dial is refused by the egress rules, and no TLS handshake starts

#### Scenario: No retry
- **WHEN** a handshake fails on the version
- **THEN** the client does not start a second handshake with a lower version

### Requirement: Effective TLS policy of the egress HTTP client in the API

The egress HTTP client SHALL use only the TLS policy that the settings resource `GET /api/dustpan/v1/settings` shows in `tls.allowTLS12` and `tls.tls12Destinations`, with their effective value, default and source. The client SHALL have no default of its own.

#### Scenario: Default policy shows in the API
- **WHEN** the server starts with no TLS setting and an operator reads `GET /api/dustpan/v1/settings`
- **THEN** the answer shows `tls.allowTLS12` `false` and `tls.tls12Destinations` empty, each with the source `default`, and a webhook to a receiver that speaks only TLS 1.2 fails with the version error

#### Scenario: Destination key shows in the API
- **WHEN** the server starts with `--tls12-destinations hooks.example.com:443` and an operator reads `GET /api/dustpan/v1/settings`
- **THEN** the answer shows `hooks.example.com:443` in `tls.tls12Destinations` with the source `flag`, and a webhook to `hooks.example.com:443` passes with TLS 1.2

### Requirement: TLS version of the sign-in clients

The OpenID Connect and OAuth 2.0 sign-in clients of the server SHALL use TLS 1.3 for each request to a provider. They SHALL allow TLS 1.2 only when the TLS policy allows it for the `host:port` of the request or for all connections. A key for a provider SHALL NOT lower the minimum of the connection to a proxy.

#### Scenario: Default
- **WHEN** the server starts with `--oidc-issuer https://idp.corp.example` and no TLS setting, and the provider speaks only TLS 1.2
- **THEN** the discovery fails, and the error names `idp.corp.example:443` and the setting `--tls12-destinations`

#### Scenario: Key for the provider
- **WHEN** the server starts with `--tls12-destinations idp.corp.example:443`
- **THEN** the discovery, the token exchange and the key set requests use TLS 1.2

#### Scenario: Stored provider
- **WHEN** a provider that the API keeps, in the mode `oidc` or `oauth`, speaks only TLS 1.2 and no key names it
- **THEN** the sign-in fails with the version error

#### Scenario: Proxy
- **WHEN** the key names the provider and the requests go through an HTTPS proxy that speaks only TLS 1.2
- **THEN** the connection to the proxy fails with the version error that names the proxy

### Requirement: LDAP connections use the TLS version policy

The LDAP sign-in method SHALL use TLS 1.3 for ldaps and for StartTLS. It SHALL allow TLS 1.2 only when the TLS policy allows it for the `host:port` of the directory or for all connections.

#### Scenario: Default
- **WHEN** the server starts with no TLS setting and a person signs in through a directory that speaks only TLS 1.2
- **THEN** the sign-in answers 503, and the log line names the `host:port` of the directory and the setting `--tls12-destinations`

#### Scenario: Key for the directory
- **WHEN** the server starts with `--tls12-destinations ldap.corp.example:636` and the provider URL is `ldaps://LDAP.corp.example`
- **THEN** the sign-in uses TLS 1.2 and passes

#### Scenario: Key for another port
- **WHEN** the server starts with `--tls12-destinations ldap.corp.example:389` and the provider uses ldaps on port 636
- **THEN** the sign-in answers 503

#### Scenario: TLS 1.1 directory
- **WHEN** the server starts with `--allow-tls12` and the directory speaks only TLS 1.1
- **THEN** the sign-in answers 503

### Requirement: Syslog sinks use the TLS version policy

A syslog sink over TLS SHALL use TLS 1.3 by default. It SHALL allow TLS 1.2 only when the TLS policy allows it for the `host:port` of the sink URL or for all connections. No configuration SHALL give a version below TLS 1.2.

#### Scenario: Default
- **WHEN** the server starts with `--audit-sink 'siem=syslog+tls://logs.example:6514'` and no TLS setting, and the collector speaks only TLS 1.2
- **THEN** the send fails, and the error names `logs.example:6514` and the setting `--tls12-destinations`

#### Scenario: Key for the collector
- **WHEN** the server starts with the same sink and `--tls12-destinations logs.example:6514`
- **THEN** the sink sends over TLS 1.2

#### Scenario: Floor
- **WHEN** a syslog sink gets a TLS configuration with the minimum version TLS 1.0
- **THEN** the sink uses TLS 1.2 as the minimum

### Requirement: A guide for one directory server

The documentation SHALL have the guide "Allow TLS 1.2 for one directory server". The guide SHALL give the setting, the key form, the risk and how to remove the key.

#### Scenario: Guide
- **WHEN** an operator opens `docs/guides/allow-tls12-one-directory-server.md`
- **THEN** the page names `--tls12-destinations`, the key form `host:port`, and the risk of TLS 1.2

### Requirement: The launcher has its own TLS flags

The launcher SHALL read `--allow-tls12` with the value `true` or `false`, and `--tls12-destinations` with a comma-separated list of `host:port` keys. It SHALL stop with the exit code 64 on a value that is not valid. It SHALL NOT read the TLS policy of another binary.

#### Scenario: Bad key
- **WHEN** the launcher starts with `--tls12-destinations '*.corp.example:443'`
- **THEN** the launcher stops with the exit code 64, and the error names `--tls12-destinations` and the rule

#### Scenario: Bad boolean
- **WHEN** the launcher starts with `--allow-tls12 yes`
- **THEN** the launcher stops with the exit code 64

### Requirement: The launcher connection to the server uses the TLS version policy

The launcher SHALL use TLS 1.3 for its calls to the server. It SHALL allow TLS 1.2 only when its flags allow it for the `host:port` of the server or for all connections.

#### Scenario: Default
- **WHEN** the launcher starts with no TLS flag and the server speaks only TLS 1.2
- **THEN** the launcher stops before it runs a step, and the log names the server `host:port` and the flag `--tls12-destinations`

#### Scenario: Key for the server
- **WHEN** the launcher starts with `--tls12-destinations dustpan.example:443` and `--server https://dustpan.example`
- **THEN** the calls to the server use TLS 1.2

#### Scenario: HTTPS proxy
- **WHEN** the launcher starts with `--tls12-destinations dustpan.example:443`, `HTTPS_PROXY` names an `https://` proxy with no key, and the proxy speaks only TLS 1.2
- **THEN** the connection to the proxy fails, and the error names the `host:port` of the proxy and the flag `--tls12-destinations`

### Requirement: The job proxy uses the TLS version policy

The job proxy SHALL use TLS 1.3 for each upstream. It SHALL allow TLS 1.2 for an upstream only when the policy allows it for the `host:port` of the rule or for all connections. The TLS that the proxy ends for a step SHALL allow TLS 1.2 only when the policy allows it for all connections.

#### Scenario: Upstream default
- **WHEN** a step calls an upstream that speaks only TLS 1.2 and the launcher has no TLS flag
- **THEN** the call fails, and the record of the proxy names the `host:port` of the upstream and the flag `--tls12-destinations`

#### Scenario: Upstream key
- **WHEN** the launcher starts with `--tls12-destinations registry.corp.example:443` and a step calls `registry.corp.example:443`
- **THEN** the call uses TLS 1.2 and passes

#### Scenario: Ended TLS with a destination key
- **WHEN** a step client speaks only TLS 1.2 and the launcher has only a destination key for that host
- **THEN** the job proxy refuses the handshake
