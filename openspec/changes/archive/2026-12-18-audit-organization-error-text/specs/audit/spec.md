## ADDED Requirements

### Requirement: The missing organization error names the valid values

The audit list route SHALL answer 400 with a text that names the `organization` parameter and the valid values, a namespace name or `@server`, when the request has no `organization` value.

#### Scenario: No organization value
- **WHEN** a caller lists audit entries with no organization value
- **THEN** the answer is 400 and the text names `organization`, a namespace name and `@server`
