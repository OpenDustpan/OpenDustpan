# store-port-checks Specification

## Purpose
The server checks the binary minimum, the state of a store check and the blob purge backlog through optional ports of its stores. This capability makes these ports required: the server does not start without one, and each check fails closed when its input is missing. It covers the start checks, the readiness check of the binary minimum and its conformance suite. It does not cover the write check of the readiness probe.

## Requirements

### Requirement: The server does not start without a port that a check needs

The server SHALL refuse to start, with `ErrMissingOption`, when the namespace store has no check of the binary minimum, when the store check has no maintenance service or no restore rows, or when the inventory reader does not count the blob purge records. The server SHALL NOT skip such a check silently.

#### Scenario: A store without the check of the binary minimum
- **WHEN** the namespace store does not implement `installation.MinimumChecker`
- **THEN** the start fails with `ErrMissingOption` and the error names `installation.MinimumChecker`

#### Scenario: A store check without restore rows
- **WHEN** the namespace store keeps store check rows but no restore rows
- **THEN** the start fails with `ErrMissingOption`

#### Scenario: No count of the blob purge records
- **WHEN** the inventory reader does not implement `inventory.BlobPurgeCounter`
- **THEN** the start fails with `ErrMissingOption`

### Requirement: Each layer fails closed on a missing input

The readiness probe SHALL fail the check `binary-minimum` when it has no check of the binary minimum. The admit step of a store check SHALL refuse when it has no maintenance service or no restore rows.

#### Scenario: Readiness without the check
- **WHEN** the readiness probe has no check of the binary minimum
- **THEN** the probe answers 503 and names `binary-minimum`

### Requirement: The instance store port holds the check of the binary minimum

`installation.InstanceStore` and `backup.RestoreLive` SHALL embed `installation.MinimumChecker`. The conformance suite `storetest.RunBinaryMinimum` SHALL check that a binary below a raised minimum gets a `*schema.MinimumError` that names both versions, and that a binary at the minimum, a dev build and a successor binary pass.

#### Scenario: A binary below the minimum
- **WHEN** the minimum goes up above the version of the binary of the store
- **THEN** `CheckBinaryMinimum` returns an error that wraps `schema.ErrBinaryBelowMinimum` and names both versions
