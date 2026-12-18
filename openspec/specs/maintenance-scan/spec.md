# maintenance-scan Specification

## Purpose

TBD - created by archiving change maintenance-batch-active-update-read. Update Purpose after archive.

## Requirements

### Requirement: Flat read count of the active work scan

The scan of the active work SHALL read the running updates of a namespace with one store read, so that the number of reads does not grow with the number of stacks.

#### Scenario: Restore on 3 and on 30 stacks
- **WHEN** a restore runs on an installation with 3 stacks and on one with 30 stacks
- **THEN** both runs make the same number of maintenance reads
