## ADDED Requirements

### Requirement: Optional limits on a named machine

The server SHALL apply every configured limit of a requirement to its machine candidate. It SHALL preserve the existing eligibility checks when limits are absent.

#### Scenario: An unrestricted machine still needs a name
- **WHEN** a token has the approve action and the requirement has no limits
- **THEN** only an otherwise eligible principal named in machineIds can fill its slot

#### Scenario: Scope and changed paths
- **GIVEN** a rule limited to a namespace, a unit, an operation and a named path set
- **WHEN** any one of these limits fails or the changed paths cannot be established
- **THEN** the approval fills no slot of that rule and the reason identifies the unmet limit

#### Scenario: Plan limits
- **GIVEN** an allowed list of resource types and addresses, no deletes and a maximum count
- **WHEN** a plan violates any limit or the evidence belongs to another plan
- **THEN** the machine cannot approve that requirement
- **AND** a refusal leaves the job waiting and records a denied audit entry
