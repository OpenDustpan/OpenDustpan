## ADDED Requirements

### Requirement: Calls to the server when the records are full

When the job proxy cannot keep the records of a request, it SHALL let a tunnel to the OpenDustpan server go on, and SHALL refuse each other request. It SHALL count each such tunnel as a missing request in its end mark.

#### Scenario: Full buffer
- **WHEN** the buffer of the records is full and the launcher opens a tunnel to the server
- **THEN** the tunnel opens, and the end mark counts one more missing request

#### Scenario: Refused records
- **WHEN** the server refused the records of the job proxy because the proxy log is full, and the launcher opens a tunnel to the server
- **THEN** the tunnel opens

#### Scenario: Another host
- **WHEN** the buffer of the records is full and a step opens a connection to another host, or to another port of the server
- **THEN** the job proxy answers 503

#### Scenario: After the end of the phase
- **WHEN** the phase ended and a step opens a tunnel to the server
- **THEN** the job proxy answers 503

### Requirement: Missing requests in the audit log

The audit entry of the end of a phase SHALL name the number of the missing requests when an end mark before the end of the phase named one or more.

#### Scenario: Missing requests before the end
- **WHEN** a job proxy sent its end mark with 3 missing requests before the phase ended
- **THEN** the audit entry of the end of the phase has the change `missing` with the value 3
