# runner-session-exchange Specification

## Purpose
A launcher or a proxy exchanges a handoff token for a job session. This capability covers which checks come before the server keeps the nonce of the proof. It does not cover the proof or the session itself.

## Requirements

### Requirement: Only a live handoff token keeps a nonce

The session exchange SHALL keep a nonce only for a handoff token that may open a session of the kind of the route.

#### Scenario: A made-up token
- **WHEN** A caller sends an exchange with a well-formed handoff token that the server does not know and a valid proof of a new key.
- **THEN** The server refuses the exchange and keeps no nonce row.

#### Scenario: A live token
- **WHEN** A runner sends an exchange with a live handoff token.
- **THEN** The server keeps one nonce row and opens the session.
