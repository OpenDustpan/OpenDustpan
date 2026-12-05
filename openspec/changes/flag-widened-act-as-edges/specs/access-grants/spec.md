## ADDED Requirements

### Requirement: Widened edges are flagged

The server SHALL enforce this rule in the write transaction and SHALL refuse and audit a violation.

#### Scenario: Target reach grows
- **WHEN** the reach of a target grows past the approved reach of an edge
- **THEN** the server flags the edge and writes an audit record

#### Scenario: Acknowledge ends the flag
- **WHEN** a covering person acknowledges a flag
- **THEN** the flag ends and the approved reach is the new reach
