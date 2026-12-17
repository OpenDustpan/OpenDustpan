## ADDED Requirements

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
