## ADDED Requirements

### Requirement: Calls to the server when the records are full

When the job proxy cannot keep the records of a request, it SHALL let only a tunnel to the exact configured OpenDustpan server host and port of the active phase go on. It SHALL pin the destination to the checked address, preserve TLS verification and normal server authorization, deny each other target, and stop at the end of the phase. It SHALL count each such tunnel as a missing request in its end mark.

#### Scenario: Full buffer
- **WHEN** the buffer of the records is full and the launcher opens a tunnel to the configured server host and port
- **THEN** the tunnel opens, and the end mark counts one more missing request

#### Scenario: Refused records
- **WHEN** the server refused the records of the job proxy because the proxy log is full, and the launcher opens a tunnel to the configured server host and port
- **THEN** the tunnel opens

#### Scenario: Another host or port
- **WHEN** the buffer of the records is full or records are refused and a step opens a connection to another host, or to another port of the server
- **THEN** the job proxy answers 503

#### Scenario: TLS verification
- **WHEN** a tunnel to the server opens through the exception
- **THEN** the connection carries the certificate of the server, and the client verifies it with its trust roots

#### Scenario: After the end of the phase
- **WHEN** the phase ended and a step opens a tunnel to the server
- **THEN** the job proxy answers 503

#### Scenario: The phase ends after a full buffer admitted the tunnel
- **WHEN** the buffer is full and the phase ends before the tunnel to the server starts
- **THEN** the job proxy answers 503

### Requirement: Missing requests in the audit log

The audit entry of the end of a phase SHALL name the number of the missing requests when an end mark before the end of the phase named one or more.

#### Scenario: Missing requests before the end
- **WHEN** a job proxy sent its end mark with 3 missing requests before the phase ended
- **THEN** the audit entry of the end of the phase has the change `missing` with the value 3

### Requirement: Runner operator alert for missing requests

When a job proxy closes with one or more missing records, the coordinator of the runner SHALL write an error log line with the operation and the number of the missing requests.

#### Scenario: A server tunnel with no record
- **WHEN** the buffer is full, a tunnel to the server goes on with no record, and the job proxy closes
- **THEN** the coordinator writes an error log line with the operation and the number 1
