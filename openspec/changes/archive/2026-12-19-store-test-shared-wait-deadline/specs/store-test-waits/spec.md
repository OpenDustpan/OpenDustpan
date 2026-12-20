## ADDED Requirements

### Requirement: A store test wait ends on the state change or at one shared deadline

A wait in a store test SHALL end when the state that it waits for changes. Its only time limit SHALL be a `stucktest` deadline of 20 minutes, which exists only to end a stuck test. A test that waits more than one time SHALL pass one deadline to all its waits, so that it waits at most 20 minutes in total.

#### Scenario: Slow swap on a loaded machine
- **WHEN** a restore swap takes 30 seconds to reach its lock wait on a loaded machine
- **THEN** `waitForSwap` goes on with the poll and the test passes

#### Scenario: Two waits of one test
- **WHEN** `checkRecovered` waits for the backup to end and then for its operation to end
- **THEN** both waits end at the same deadline
