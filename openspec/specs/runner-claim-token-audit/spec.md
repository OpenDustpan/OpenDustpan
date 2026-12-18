# runner-claim-token-audit Specification

## Purpose
The runner claims routes accept a job token. This capability covers the audit entry of a job token that the server refuses on those routes. It does not cover the claims themselves.

## Requirements

### Requirement: A refused job token on the claims routes is audited

The server SHALL write one denied audit entry, with a fixed reason, for a job token that the claims routes refuse. The server SHALL limit these entries to one for each client network and reason in a window.

#### Scenario: A forged token flood
- **WHEN** A caller sends 20 requests with a job token that the server does not know.
- **THEN** Each answer is 401 and the audit log holds one entry with the reason `job-token-ended`.

#### Scenario: A value that is not a token
- **WHEN** A caller sends a bearer value that is not a job token.
- **THEN** The answer is 401 and the entry has the reason `job-token-invalid`.
