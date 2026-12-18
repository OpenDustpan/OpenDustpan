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

### Requirement: The assignment of an apply phase names its plan

The session exchange of an apply phase SHALL answer an assignment whose `plan`
holds the ID of the plan that the latest earlier plan phase of the job stored,
and the kind, size and SHA-256 of each part. The server SHALL take the plan from
the job of the claim and SHALL NOT read a plan from the request. The assignment
of a plan phase, of a sweep, and of an apply phase whose job stored no plan
SHALL have no `plan`.

#### Scenario: An apply phase after a stored plan
- **WHEN** a launcher exchanges the handoff token of an apply phase whose job stored a plan with two parts
- **THEN** the assignment names the plan ID and the kind, size and SHA-256 of both parts

#### Scenario: An apply phase with no stored plan
- **WHEN** a launcher exchanges the handoff token of an apply phase whose job stored no plan
- **THEN** the assignment has no plan

#### Scenario: A plan phase after an earlier plan
- **WHEN** a job has the phases plan, apply and plan, and the first plan phase stored a plan
- **THEN** the assignment of the second plan phase has no plan
