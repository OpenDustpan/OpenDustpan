## ADDED Requirements

### Requirement: A save shows the groups of an identity provider

When a person saves an approval rule, an approval default, a gate or an access limit that names a group which an identity provider fills, the server SHALL list the group in the answer, with its trust and with the number of active members that the identity provider added.

#### Scenario: Group that is not trusted
- **WHEN** a namespace administrator saves an approval rule that names a group with four members from the identity provider and no trust
- **THEN** the answer lists the group with `trusted` false and `providerMembers` 4

#### Scenario: Group with local members only
- **WHEN** the rule names a group that no mapping names and that has local members only
- **THEN** the list in the answer is empty
