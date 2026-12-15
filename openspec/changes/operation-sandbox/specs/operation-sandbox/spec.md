## ADDED Requirements

### Requirement: Sandbox only

The system SHALL use only flagged sandbox read entries and never start an apply.

#### Scenario: Sandbox only

- **WHEN** a proposed image runs in sandbox mode
- **THEN** the system must use only flagged sandbox read entries and never start an apply

### Requirement: No fallback

The system SHALL refuse the preview without opening the source profile.

#### Scenario: No fallback

- **WHEN** the sandbox profile disappears
- **THEN** the system must refuse the preview without opening the source profile

### Requirement: Close review

The system SHALL cancel active work and reconcile cleanup through the existing review-unit lifecycle.

#### Scenario: Close review

- **WHEN** the review closes during execution
- **THEN** the system must cancel active work and reconcile cleanup through the existing review-unit lifecycle
