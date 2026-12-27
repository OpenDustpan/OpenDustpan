## MODIFIED Requirements

### Requirement: Audit each dispatch refusal

The server SHALL write one denial audit entry for each refusal of a start by the freeze check. For a queued job, the server SHALL write one denial audit entry in each pass that refuses dispatch because of a freeze, and SHALL show the freeze in the job. The server SHALL keep the refusal if the entry write fails.

#### Scenario: Gate refusal before the transaction writes its own entry
- **WHEN** a gate before the store transaction refuses a dispatch because of an active freeze
- **THEN** the server writes one denial audit entry in its own fenced write right after the refusal, with the freeze ID, the refused action and the reason

#### Scenario: Failed entry write keeps the refusal
- **WHEN** a gate refuses a dispatch and the write of its denial entry fails
- **THEN** the server logs the write failure, keeps the dispatch refused and does not allow it

#### Scenario: Each fail-closed refusal writes an entry
- **WHEN** the freeze check returns an error other than the frozen error (no freeze store, a failed read of the active freeze, or a read that exceeds its bound) and refuses the dispatch
- **THEN** the server writes one denial audit entry that names the reason of that error

#### Scenario: Reconcile writes one entry for each freeze that holds a job
- **WHEN** a freeze first refuses dispatch of a queued job and the wait write succeeds
- **THEN** the server saves the wait and one denial in the same transaction
- **AND** the server writes no second denial for that job in that pass

#### Scenario: Reconcile writes one entry per refused job in each pass
- **WHEN** the reconcile loop refuses a queued job because of the same active freeze in two passes
- **THEN** the server writes one denial audit entry for that job in each pass
- **AND** the job shows the wait reason and the freeze ID without another update to the job in the second pass

#### Scenario: Another freeze writes another entry
- **WHEN** the freeze that holds a queued job ends, and another freeze holds the job in the next pass
- **THEN** the server writes one more denial audit entry, with the ID of the other freeze

#### Scenario: Job that cannot show the freeze
- **WHEN** the reconcile loop refuses a queued job because of an active freeze, and the write of the wait into the job fails or is not permitted
- **THEN** the server writes one denial audit entry in that pass, and tries the write of the wait again in the next pass

#### Scenario: Job that waits again after a new plan
- **WHEN** a job that showed a freeze runs a new plan phase and then waits again in the same freeze
- **THEN** the server writes one more denial audit entry for that job in each pass that refuses dispatch

#### Scenario: Another freeze with an ID that is not valid
- **WHEN** a queued job shows a freeze with an ID, and a freeze with an empty ID or an ID that is not valid refuses its dispatch
- **THEN** the server writes one denial audit entry in that pass
