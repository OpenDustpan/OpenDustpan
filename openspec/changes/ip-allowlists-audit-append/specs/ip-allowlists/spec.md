## ADDED Requirements

### Requirement: Conditional append of an audit entry

The audit port SHALL offer one call that appends an entry only when the newest entry of the same action in the same scope differs, and that reads and appends in one transaction under the audit lock of the scope.

#### Scenario: No earlier entry
- **WHEN** the scope has no entry of the action and the decision function answers true
- **THEN** the call appends one entry and answers that it appended

#### Scenario: Same entry
- **WHEN** the newest entry of the action is the same and the decision function answers false
- **THEN** the call appends nothing and answers that it did not append

#### Scenario: Two concurrent calls
- **WHEN** two calls with the same input run together
- **THEN** exactly one entry is appended

#### Scenario: Entry of another action
- **WHEN** an entry of another action is newer than the newest entry of the action
- **THEN** the decision function receives the newest entry of the action and not the entry of the other action

#### Scenario: Stale fence
- **WHEN** the fence of the call is stale
- **THEN** the call is refused and nothing is appended
