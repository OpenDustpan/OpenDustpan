## ADDED Requirements

### Requirement: A 4xx answer of an inventory command names one step

An inventory command of the CLI SHALL add one step to the text of a 401, 403 or 404 answer: set the admin token, ask for a grant, or check the namespace and the name.

#### Scenario: Access denied
- **WHEN** `opendustpan runner pools list` gets a 403 answer
- **THEN** the error holds the server message, the step to ask a site administrator for a grant and the command to run again
