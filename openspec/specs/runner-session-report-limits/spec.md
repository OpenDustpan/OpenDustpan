# runner-session-report-limits Specification

## Purpose

The server bounds the reports that a runner sends in a job session: the size of each log chunk, the first exit code, which a later report cannot change, and an audit entry for each refused report.

## Requirements

### Requirement: bound log chunks

When a launcher sends a log chunk, the server SHALL refuse the chunk when it has more than 65536 bytes.

#### Scenario: chunk at the bound stored
- **WHEN** a log chunk has exactly 65536 bytes
- **THEN** the server stores the chunk and answers 204.

#### Scenario: oversize chunk refused
- **WHEN** a log chunk has 65537 bytes
- **THEN** the server answers 400 `invalid` with the message "a log chunk has at most 65536 bytes", stores nothing, and the refusal reason is `chunk-too-large`.

#### Scenario: oversize chunk is not read to the end
- **WHEN** a client sends a chunk body of 8 MiB
- **THEN** the server reads at most 65537 bytes of the body.

### Requirement: keep first exit code

When a launcher reports the exit of a step that already has an exit code, the server SHALL keep the first code.

#### Scenario: same code is accepted
- **WHEN** a launcher reports the same exit code twice
- **THEN** the server answers 204 and changes nothing.

#### Scenario: other code refused
- **WHEN** a launcher reports exit code 1 after exit code 0
- **THEN** the server answers 409 `conflict` and the stored code stays 0.

### Requirement: audit refused reports

When the server refuses a log chunk or an exit report after the proof check, the server SHALL write one audit entry with the claim, the job, the step and the reason.

#### Scenario: refused exit report audited
- **WHEN** the server refuses an exit report for another exit code, after the proof check
- **THEN** the audit log holds one entry with the action `runner.step.end-refused`, the claim, the job, the step and the reason.

#### Scenario: refused chunk audited
- **WHEN** the server refuses a log chunk of 65537 bytes
- **THEN** the audit log holds one entry with the action `runner.log.refused` and the reason `chunk-too-large`.

#### Scenario: the refusal stands when the audit append fails
- **WHEN** the audit write for a refused exit report fails, or the limiter drops the entry
- **THEN** the server still answers the refusal with the same status code.

### Requirement: audit unverified step-end refusals

When the server refuses a request on the step-end route before it verifies a session, the server SHALL write one audit entry in the installation scope with the reason and a mark that the subject is not verified. The reason is `release`, `body-too-large`, `body-unreadable`, `bad-proof-header`, `subject-bound`, `unknown-session`, `claim-lost`, `retired`, `unavailable` or `bad-proof`.

#### Scenario: exit report under a lost claim audited as unverified
- **WHEN** a launcher sends an exit report with a handoff token whose claim is not live (a takeover or an expired lease)
- **THEN** the server answers 409 `claim-lost` and the audit log holds one entry with the action `runner.step.end-refused`, the reason `claim-lost`, the hash of the session ID of the proof subject and a mark that the subject is not verified.
- **AND** the entry has no claim, no job, no runner ID and no token text, and the entry is in the installation scope.

#### Scenario: every refusal before the proof check audited as unverified
- **WHEN** a request to the step-end route is refused for one of the reasons in the table
- **THEN** the audit log holds one entry with the action `runner.step.end-refused` (the shared session check may also write its own `runner.session.refused` entry), the reason of the table and the unverified mark, in the installation scope, and the answer to the client does not change
- **AND** the entry has the hash of the session ID only where the table says so

| Refusal | Reason | Session hash |
| --- | --- | --- |
| no release header, an unparsable one, or one outside the skew | `release` | no |
| body over the protocol bound | `body-too-large` | no |
| body that cannot be read to the end, for example a client that stops the body in the middle | `body-unreadable` | no |
| proof header that does not parse, including an empty or malformed `sub=` value | `bad-proof-header` | no |
| proof subject over the bound | `subject-bound` | no |
| runner.ErrNotFound | `unknown-session` | yes |
| runner.ErrClaimLost | `claim-lost` | yes |
| runner.ErrRetired | `retired` | yes |
| any other error of the session lookup | `unavailable` | yes |
| signature, time or nonce of the proof refused | `bad-proof` | yes |

#### Scenario: exit report with a cut body audited as unreadable
- **WHEN** a client starts an exit report and stops the body in the middle
- **THEN** the server answers 400 `invalid` and the audit log holds one entry with the action `runner.step.end-refused`, the reason `body-unreadable` and the unverified mark, in the installation scope
- **AND** the entry has no session hash, and neither the response nor the entry has the text of the read error.

#### Scenario: other routes are not in this requirement
- **WHEN** a request to another runner route is refused by `checkRelease` or `readBody`
- **THEN** this requirement does not apply, and the capability `runner-request-refusal-audit` covers those routes.

### Requirement: unverified refusal entries hold no subject

An audit entry of a step-end refusal before the server verifies a session SHALL hold the hash of the session ID when a session ID is parsed and in bounds, and no claim, no job, no runner ID, no token and no proof.

#### Scenario: client address is cleaned in the entry
- **WHEN** the client address of a refused exit report holds CR or LF, or is longer than the bound
- **THEN** the entry holds the address with no CR and no LF and cut to the bound

### Requirement: bound unverified refusal entries

A denial limiter keyed by client IP, action, reason and scope SHALL bound the audit entries of the refusals before the proof check, and a report over the limit SHALL still be refused.

#### Scenario: a flood of unauthenticated refusals is bounded
- **WHEN** one client sends more refused reports for one reason than the limiter allows in one window
- **THEN** each report gets its refusal and the audit log holds a bounded number of entries plus one count entry for the rest.
