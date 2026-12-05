## ADDED Requirements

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
