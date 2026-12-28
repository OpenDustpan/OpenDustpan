## ADDED Requirements

### Requirement: The cleanup of item keys has its own principal

The server SHALL delete the item key blobs that no record names as the principal `housekeeping:item-key-cleanup`, with a stored grant of the role `housekeeping-item-key-cleanup` on each namespace. The role SHALL hold the action `namespace:clean-up-item-keys` and no other action. The server SHALL write this grant in the transaction of each namespace creation.

#### Scenario: Role of the cleanup
- **WHEN** an operator reads the role `housekeeping-item-key-cleanup`
- **THEN** the role holds `namespace:clean-up-item-keys` and no other action

#### Scenario: A revoked grant
- **WHEN** an operator revokes the grant on a namespace
- **THEN** the next run deletes no key blob of that namespace, and the audit log has an entry with the outcome denied
