## ADDED Requirements

### Requirement: Sandbox only

The system SHALL use only flagged sandbox read entries and never start an apply.

#### Scenario: Sandbox only

- **WHEN** a proposed image runs in sandbox mode
- **THEN** the system must use only flagged sandbox read entries and never start an apply

#### Scenario: Apply from a sandbox preview

- **WHEN** a sandbox preview sends a state write, a lock or a state operation
- **THEN** the backend must refuse it and write an audit entry with the outcome denied

### Requirement: No fallback

The system SHALL refuse the preview without opening the source profile.

#### Scenario: No fallback

- **WHEN** the sandbox profile disappears
- **THEN** the system must refuse the preview without opening the source profile and write an audit entry with the outcome denied

#### Scenario: Flag removed before dispatch

- **WHEN** the flag "allowed for untrusted previews" of a sandbox entry is removed between the decision and the dispatch
- **THEN** the system must refuse the dispatch, deliver no entry and write an audit entry with the outcome denied

### Requirement: Close review

The system SHALL cancel active work and reconcile cleanup through the existing review-unit lifecycle.

#### Scenario: Close review

- **WHEN** the review closes during execution
- **THEN** the system must cancel active work and reconcile cleanup through the existing review-unit lifecycle

#### Scenario: Preview after close

- **WHEN** a preview starts for a review that is closed
- **THEN** the system must refuse the start and write an audit entry with the outcome denied
