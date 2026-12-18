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

### Requirement: A trust rule write checks the protected groups of its principal

For a create of a trust rule, and for each update of one, the server SHALL
apply the protected group check of a token issue to the principal of the
rule, before the write and again in the write transaction. A holder of
`principal:manage-tokens` on that principal alone SHALL get the check too.

#### Scenario: The author lacks independent cover

- **WHEN** a person who holds `principal:manage-tokens` on the principal alone makes a trust rule for a principal in a protected group
- **THEN** the server returns 403 with `token.outside-reach`, identifies the group and the missing actions, audits the refusal and stores no rule

#### Scenario: A membership changes during the write

- **WHEN** a protected membership of the principal takes effect after the check before the write and before the store write of a create or an update
- **THEN** the server refuses the write, stores no rule and keeps the stored rule unchanged
