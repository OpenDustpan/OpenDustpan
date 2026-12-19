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

The session exchange of an apply phase right after a plan phase SHALL answer an
assignment whose `plan` holds the ID of the plan that this plan phase stored,
and the kind, size and SHA-256 of each part. The server SHALL take the plan from
the job of the claim and SHALL NOT read a plan from the request. The assignment
of a plan phase, of a sweep, and of an apply phase with no plan phase right
before it SHALL have no `plan`.

Before it sends the plan, and before each read of a part, the server SHALL check
that the job is the job of the claim, that its unit is in the namespace of the
pool of the runner, and that the phase belongs to the operation of the session,
and SHALL answer 409 `claim-lost` otherwise. It SHALL check the stored plan with
an allowlist (it exists, it is not redacted, its ID, the kind, size and hash of
each part, one part `plan-apply`) and SHALL answer 409 `plan-stale` otherwise.
Each refusal SHALL write one denied `runner.session.refused` entry that holds a
reason code and no text of the stored plan.

#### Scenario: An apply phase after a stored plan
- **WHEN** a launcher exchanges the handoff token of an apply phase whose job stored a plan with two parts
- **THEN** the assignment names the plan ID and the kind, size and SHA-256 of both parts

#### Scenario: An apply phase with no stored plan
- **WHEN** a launcher exchanges the handoff token of an apply phase whose plan phase stored no plan
- **THEN** the answer is 409 `plan-stale`, and one denied entry holds the reason `no-plan`

#### Scenario: A stored plan that is not valid
- **WHEN** the stored plan of the job has a hash that is not lowercase hex, or no part `plan-apply`
- **THEN** the exchange and the read of a part answer 409 `plan-stale`, send no hash, and one denied entry holds the reason `plan-invalid`

#### Scenario: A job that is not bound to the claim
- **WHEN** the job of the claim is in another namespace than the pool, or its phase names another operation
- **THEN** the answer is 409 `claim-lost`, and one denied entry holds the reason code

#### Scenario: A plan phase after an earlier plan
- **WHEN** a job has the phases plan, apply and plan, and the first plan phase stored a plan
- **THEN** the assignment of the second plan phase has no plan
