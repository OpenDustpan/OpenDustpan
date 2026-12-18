# follower-triggers Specification

## Purpose
A follows trigger declares an edge from a source unit to the unit that follows it. This capability covers the check of the source at the time of the save. It does not cover the loop check or the limits.

## Requirements

### Requirement: A follows trigger needs a live source

The store SHALL save a follows trigger only when its source is a live unit of the inventory at the time of the write, in the same transaction as the write.

#### Scenario: A source that a delete removed
- **WHEN** A person saves a follows trigger, and a delete of the source is done before the write.
- **THEN** The store refuses the save with "unit not found" and writes no row.

#### Scenario: A save and a delete at the same time
- **WHEN** A follower save and a normal delete of its source run at the same time.
- **THEN** Either the delete is refused and the trigger is stored, or the delete is done and the save is refused. No declared edge points at a deleted unit.
