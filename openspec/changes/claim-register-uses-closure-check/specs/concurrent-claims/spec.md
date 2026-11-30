## MODIFIED Requirements

### Requirement: Replace claim is a conflict until the closure test

When a caller registers a claim that holds a replace action, the server SHALL read the stored plan of the runner job, compare its plan graph with the graph of each live accepted claim, and store the claim only when the checker proves them disjoint. The server SHALL answer 409 with the code `claim-overlap` and the blocking claim ID when the closure reaches a live claim, and 409 with the unproven-closure code of the runner protocol for each other result, and SHALL store no claim for a refusal. A claim with a replace action and no runner job SHALL stay refused with 409 and the unproven-closure code.

#### Scenario: Disjoint replacement accepted
- **WHEN** a runner job registers a claim with a replace action whose closure stays in its own plan, and the live claims are disjoint
- **THEN** the server stores the claim as accepted

#### Scenario: Closure reaches a live claim
- **WHEN** a live claim reads an address of the closure of the replacement
- **THEN** the server answers 409 `claim-overlap` with the blocking claim ID and stores no claim

#### Scenario: No stored plan
- **WHEN** the runner job has no stored plan
- **THEN** the server answers 409 with the unproven-closure code and stores no claim

#### Scenario: Live claim of the local wrapper
- **WHEN** the only live claim has no runner job
- **THEN** the server answers 409 with the unproven-closure code and stores no claim

#### Scenario: Replacement without a runner job
- **WHEN** the local wrapper registers a claim with a replace action
- **THEN** the server answers 409 with the unproven-closure code and stores no claim
