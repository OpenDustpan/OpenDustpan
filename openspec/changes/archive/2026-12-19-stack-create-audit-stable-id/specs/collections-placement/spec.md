## ADDED Requirements

### Requirement: The entry of a stack create names the stable stack ID
A placed stack create SHALL append one audit entry of the kind `change` with the action `collection:create-unit` in the transaction of the create, and the entry SHALL hold the stable ID of the new stack as its object ID. A create that the store refuses SHALL append no such entry.

#### Scenario: A create and two refused creates
- **WHEN** a stack is made in a collection, then the same name is made again, and then a stack is made into a collection ID that is not stored
- **THEN** the namespace has one `collection:create-unit` entry, with the ID of the first stack
