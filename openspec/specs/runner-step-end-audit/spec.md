# runner-step-end-audit Specification

## Purpose
A launcher reports the end of a step. This capability covers the audit entry of a report that the server refuses. It does not cover the reasons of a refusal.

## Requirements

### Requirement: The reads for a refused exit report end at a deadline

The server SHALL end the reads of the runner and of the claim, for the audit entry of a refused exit report, after at most 5 seconds, also when the client closed the request.

#### Scenario: A store that does not answer
- **WHEN** The store of the runners and of the claims never answers during a refused exit report.
- **THEN** The reads end at the deadline and the entry has the placeholder job and no namespace.
