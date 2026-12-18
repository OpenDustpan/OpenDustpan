## ADDED Requirements

### Requirement: Slow and idle peers end on the limits

The job proxy SHALL answer 504 with the record reason `timeout` when a host sends no response header before the response header limit, and SHALL end an inspected connection that moves no byte after its TLS handshake. The tests of these limits SHALL run on a fake clock, so that a stall of the test process cannot pass a limit of another phase of the connection.

#### Scenario: Slow host
- **WHEN** a host does not answer a request through an inspect rule before the response header limit
- **THEN** the client gets 504 and the record of the request has the reason `timeout`

#### Scenario: Idle inspected connection
- **WHEN** a client finishes the TLS handshake of an inspected connection and then sends no byte
- **THEN** the job proxy ends the connection

#### Scenario: Stall of the test process
- **WHEN** the test process stops for longer than a limit during the CONNECT or a TLS handshake
- **THEN** the fake clock does not move during the stop, and the test result does not change
