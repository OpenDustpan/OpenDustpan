## ADDED Requirements

### Requirement: Optional safeguards for an approver token

An administrator SHALL be able to require a fresh step at token creation and select a short lifetime without requiring all teams to configure both measures.

#### Scenario: A short lived token
- **GIVEN** a creation policy that requires a fresh step
- **WHEN** the creator supplies the step and requests a permitted short lifetime
- **THEN** the issued token expires at the requested time and cannot approve afterwards
