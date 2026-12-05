## ADDED Requirements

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

#### Scenario: Plain fallback
- **WHEN** the database URL has `sslmode=prefer`
- **THEN** the store keeps the plain fallback of the URL, and the reference page says to use `sslmode=verify-full`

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
