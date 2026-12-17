## ADDED Requirements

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
