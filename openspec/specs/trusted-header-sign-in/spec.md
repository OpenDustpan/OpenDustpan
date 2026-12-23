# trusted-header-sign-in Specification

## Purpose
This capability covers the sign-in of a person through a proxy that sends a
signed token in a request header: which connection may send the header, which
mode the server accepts, and the removal of a forged header. It stops at the
session. The groups of a person and a fresh authentication are not part of it.

## Requirements

### Requirement: Proxy list gate

When trusted-header sign-in is on, the server SHALL accept the signed header token only from a TCP peer on the proxy list of that provider.

#### Scenario: Unnamed proxy
- **WHEN** the header arrives from a TCP peer outside the list
- **THEN** the server gives 401 with code `sign-in.untrusted-proxy` (NEW), opens no session, and writes an audit entry with the TCP peer address.

#### Scenario: Spoofed forwarded header
- **WHEN** a request from an unlisted TCP peer carries an X-Forwarded-For header with a listed address
- **THEN** the server gives 401 with code `sign-in.untrusted-proxy` and records the TCP peer address, not the forwarded address.

#### Scenario: IPv6 range
- **WHEN** the TCP peer is an IPv6 address inside a listed IPv6 CIDR range and the token is valid
- **THEN** the server accepts the token.

#### Scenario: Empty list
- **WHEN** the proxy list of the provider is empty
- **THEN** the provider is off and the server opens no session.

### Requirement: Signed token mode only

The server SHALL accept a header provider only in the `jwt` mode.

#### Scenario: Plain mode refused
- **WHEN** an administrator creates a header provider with the mode `plain`
- **THEN** the server gives 400 and stores no provider.

### Requirement: Removal of a forged header

The server SHALL remove the header of each enabled header provider from a request before any route except the health checks reads it, unless the TCP peer is on the proxy list of a provider that reads this header. While the server has not read the providers once, it SHALL refuse each request except the health checks.

#### Scenario: Header from another address
- **WHEN** a request to any route except the health checks carries the header of an enabled provider from a TCP peer that is on the proxy list of no provider that reads this header
- **THEN** the handler of the route does not get the header.

#### Scenario: Providers not read yet
- **WHEN** the server started and its first read of the providers fails
- **THEN** each request except the health checks gets 503 and reaches no handler.

#### Scenario: Damaged provider
- **WHEN** the stored settings of a provider are not valid, also while it is disabled
- **THEN** the server removes the headers of the presets, and the header of that provider if its name is valid, from each request except the health checks and except a request from a proxy of a sound provider that reads the same header. The provider signs nobody in.
