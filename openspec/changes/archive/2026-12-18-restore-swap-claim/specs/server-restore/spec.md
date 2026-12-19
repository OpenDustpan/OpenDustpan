## ADDED Requirements

### Requirement: The swap copies the durable operations in two passes

The server SHALL copy the durable operations and their steps of the live data into the restored data in two passes. The first pass SHALL run before the swap locks the durable control tables, so that a renewal of the claim of the restore does not wait for it. The second pass SHALL run under the lock and SHALL change only the rows that differ, so that the restored data ends with the rows of the live data at the lock. The server SHALL NOT change the lease of 30 seconds.

#### Scenario: A slow first pass keeps the claim
- **WHEN** the swap is held in the first pass, or after it, for longer than the lease while the worker renews the claim
- **THEN** each renewal succeeds, the swap runs once, and the restore operation succeeds with no expiry

#### Scenario: An operation and its step land during the first pass
- **WHEN** an operation and its step commit after the first pass copied the operations and before it copies the steps
- **THEN** the first pass skips that step and does not fail, and the second pass copies it

#### Scenario: Live rows change after the first pass
- **WHEN** a claim renews, an operation ends, and a new operation and a new step land after the first pass
- **THEN** after the swap the durable operations and steps equal the live rows at the lock, in all columns

### Requirement: A swap rolls back at most 3 times

The server SHALL count each try of the swap step of a restore on the restore row, under the fence of the step, before the swap. When 3 earlier tries rolled back, the server SHALL end the restore failed with the error `restore swap rolled back 3 times; the live data did not change; see the restore guide`, before it swaps again. The server SHALL append an audit entry at the first rollback and at the limit.

#### Scenario: Three rollbacks end the restore
- **WHEN** the swap of a restore rolls back in each try
- **THEN** the swap runs 3 times, the restore ends failed with the error of the limit, and the audit log holds the entry of the first rollback and the entry of the limit

#### Scenario: Fewer rollbacks let the restore succeed
- **WHEN** the swap rolls back 2 times and commits at the third try
- **THEN** the restore succeeds and the audit log holds only the entry of the first rollback

#### Scenario: A stale holder counts no try
- **WHEN** a holder whose claim another worker took counts a swap try
- **THEN** the store refuses it with `durable.ErrClaimLost` and the count does not change
