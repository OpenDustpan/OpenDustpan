## ADDED Requirements

### Requirement: Token issue checks the protected groups of the recipient

For creation and rotation the server SHALL require the issuer to cover
each protected group of the recipient in the write transaction, including
when the issuer holds the right on that principal. The server SHALL exclude
all paths through the recipient from this comparison except for self-issue.

#### Scenario: The issuer lacks independent cover

- **WHEN** the issuer can reach a protected group only through the recipient
- **THEN** the server returns 403, identifies the group and the missing actions on readable objects, audits the refusal and changes no token

#### Scenario: The issuer has independent cover

- **WHEN** the authorized issuer covers each protected group without a path through the recipient
- **THEN** the server permits the issue or rotation if the other token checks pass

#### Scenario: A person makes a personal token

- **WHEN** a person makes a token for the same person
- **THEN** the comparison keeps the reach of that person

#### Scenario: A membership changes

- **WHEN** a protected membership takes effect before the write and the issuer lacks cover
- **THEN** the server refuses the write and leaves any previous token unchanged
