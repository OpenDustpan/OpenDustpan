## MODIFIED Requirements

### Requirement: Check the collection of a write on the read of the workspace

The server SHALL check the collection of a lock or a state write on the read of the workspace that the write uses, and SHALL NOT add a read for the check. The domain service SHALL check it again on the read of its own write. A workspace in no collection takes no lock and no state.

#### Scenario: Removed between two reads
- **WHEN** a collection stops holding the workspace after the first read of a lock and before the read of the write
- **THEN** the lock is refused with `collection.ErrNoCollection` and the workspace stays free

#### Scenario: Retry after a lost compare-and-swap
- **WHEN** a lock of the TFE-compatible API loses the compare-and-swap and the next read shows no collection
- **THEN** the server answers 409 `unit.no-collection` and calls the service one time

#### Scenario: State POST of the OpenTofu HTTP backend
- **WHEN** a state POST of the OpenTofu HTTP backend, with or without a lock ID, names an existing workspace that no collection holds
- **THEN** the server answers 409 with the move command, writes one denied audit entry with the reason "workspace is in no collection", and stores no state
