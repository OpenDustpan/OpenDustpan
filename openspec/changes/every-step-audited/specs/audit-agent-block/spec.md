## MODIFIED Requirements

### Requirement: Fixed field order

When the agent/1 block is written, the server SHALL encode the fields in the order agentRun, agentSession, tool, argsDigest, breakGlass as true or false, secretStage, approvalID, each length-prefixed.

#### Scenario: Order
- **WHEN** two entries swap the values of agentRun and agentSession
- **THEN** their hashes differ

#### Scenario: Empty field inside the block
- **WHEN** an entry sets only agentRun
- **THEN** the block still holds all seven fields, each length-prefixed

#### Scenario: A block with only the approval ID
- **WHEN** a session or approval lifecycle entry sets only approvalID
- **THEN** the server accepts the block, and the block still holds all seven fields, each length-prefixed

#### Scenario: Other partial blocks stay refused
- **WHEN** a block sets only the tool, the arguments digest or the secret stage, with no agentRun, no agentSession and breakGlass false
- **THEN** the server refuses the block

#### Scenario: The seventh field is the approval ID
- **WHEN** an agent step runs under an approval and the server writes its entry
- **THEN** the seventh field holds the stable ID of that approval, and the API answer names it `approvalID`
