## ADDED Requirements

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
