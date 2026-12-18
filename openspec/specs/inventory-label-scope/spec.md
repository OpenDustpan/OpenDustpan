# inventory-label-scope Specification

## Purpose
The unit query of the inventory reads labels to filter and to describe units. This capability states that a label row counts only for a unit of its own namespace, on every store. It does not cover who may read the units of a namespace.

## Requirements

### Requirement: Labels belong to the namespace of their unit

The unit query SHALL read a label of a unit only from a label row with the namespace of the unit. A label row with another namespace SHALL NOT be returned and SHALL NOT satisfy a label filter. This applies to the first label filter, to each later label filter and to the labels that the page returns.

#### Scenario: A label row names a unit of another namespace
- **WHEN** a label row in namespace "acme" names the unit ID of a unit in namespace "other", and a caller filters the units of "acme" by this label
- **THEN** the page is empty

#### Scenario: A label row of another namespace names a unit
- **WHEN** a label row in namespace "other" names the unit ID of a unit in "acme"
- **THEN** the unit of "acme" does not return this label, and no label filter on it matches the unit
