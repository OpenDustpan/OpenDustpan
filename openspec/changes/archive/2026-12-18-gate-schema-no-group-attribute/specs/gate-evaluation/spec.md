## ADDED Requirements

### Requirement: No gate schema attribute reaches a group

A gate schema and the access schema SHALL NOT have an attribute or a tag of an entity type, or a context field, whose type is `Group`, a set of `Group`, or an entity type with `Group` among its ancestors. A context field SHALL NOT have an entity type. A test SHALL load each schema and fail when one of these types is present, and the failure SHALL name the rule that depends on it: the group check of a policy finds a group only as a group literal.

#### Scenario: Each schema of the engine
- **WHEN** the test builds the schema of each decision point and the access schema
- **THEN** no attribute, tag or context field reaches a group

#### Scenario: A schema field that reaches a group
- **WHEN** a schema gets a context field of type `Group`, or a field of an entity type with a `Group` parent
- **THEN** the test fails and names the schema, the field and the rule
