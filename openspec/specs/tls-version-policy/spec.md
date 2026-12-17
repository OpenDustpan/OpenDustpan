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
