## ADDED Requirements

### Requirement: Scoped exemption

The system SHALL waive only that requirement and record the rule and actor while retaining wider requirements.

#### Scenario: Scoped exemption

- **WHEN** a verified actor matches the trusted exemption
- **THEN** the system must waive only that requirement and record the rule and actor while retaining wider requirements

#### Scenario: Exemption with an unflagged entry

- **WHEN** an exempt actor starts a preview that needs an entry without the flag "allowed for untrusted previews"
- **THEN** the system must wait for the preview approval of that entry and write an audit entry with the reason

#### Scenario: Uncertain actor

- **WHEN** the head has commits pushed by another person, a forged commit author, or a pusher with no stored link to a principal
- **THEN** the system must give no exemption, wait and write an audit entry with the reason

### Requirement: Exemption lifetime

The system SHALL require a reason and a creator choice of expiry, show explicit no expiry prominently, send advance notice and record each lapse.

#### Scenario: Missing reason or expiry choice

- **WHEN** the creator omits either field
- **THEN** refuse the exemption

#### Scenario: No expiry

- **WHEN** the creator selects no expiry
- **THEN** show that choice in the API and form and keep it in the audit record

#### Scenario: Expiry

- **WHEN** a dated exemption approaches its end
- **THEN** send notice before expiry and stop applying it at expiry with a lapse record
