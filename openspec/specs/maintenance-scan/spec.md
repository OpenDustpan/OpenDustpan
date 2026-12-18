# maintenance-scan Specification

## Purpose

The scan of the active work finds the updates that run now, so that maintenance mode waits for them. It reads them in a way that keeps the read count flat as the number of stacks grows.

## Requirements

### Requirement: Flat read count of the active work scan

The scan of the active work SHALL read the running updates of a namespace with one store read, so that the number of reads does not grow with the number of stacks.

#### Scenario: Restore on 3 and on 30 stacks
- **WHEN** a restore runs on an installation with 3 stacks and on one with 30 stacks
- **THEN** both runs make the same number of maintenance reads
