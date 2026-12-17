# source-filter-sweeps Specification

## Purpose
A namespace administrator can see which sweep reports the server accepts from a runner. The server checks the pool, header and report bounds before it accepts findings. This spec covers report intake and refusals, not how the runner collects the records.

## Requirements

### Requirement: Report header check

When a runner sends a sweep report, the server SHALL refuse a header with a wrong format, an unknown version, or a scope or region outside the target, with status 400 and the code invalid.

#### Scenario: Extra scope
- **WHEN** the header lists a scope outside the target
- **THEN** the server answers 400 invalid and the sweep ends failed

#### Scenario: Unknown version
- **WHEN** the header has a version that the server does not know and the report goes through StoreSweepReport
- **THEN** the server answers 400 invalid, the sweep ends failed and one audit entry is written

#### Scenario: Header inside the target
- **WHEN** the header lists only scopes and regions of the target
- **THEN** the server reads the records

### Requirement: No blob for a refused header

The server SHALL check the report header before it creates the report blob.

#### Scenario: Bad header
- **WHEN** the header is refused
- **THEN** the blob store holds no blob for the report

### Requirement: Report bounds

The server SHALL refuse a report over 1 GiB, over 5,000,000 records or with a line over 64 KiB with status 413 and the code invalid. It SHALL refuse a record with more than 50 tags, a tag key over 128 bytes or a tag value over 256 bytes, and a header with more than 1,000 scopes, with status 400 and the code invalid.

#### Scenario: Tag key over the bound
- **WHEN** a record has a tag key of 129 bytes
- **THEN** the server answers 400 invalid and the sweep ends failed

#### Scenario: Tag value over the bound
- **WHEN** a record has a tag value of 257 bytes
- **THEN** the server answers 400 invalid and the sweep ends failed

#### Scenario: Tag key at the bound
- **WHEN** a record has a tag key of 128 bytes and a tag value of 256 bytes
- **THEN** the server accepts the record

### Requirement: Pool check at intake

When a runner sends a sweep report, the server SHALL check that the pool of the claim is a pool of the namespace of the sweep with the sweep purpose, and SHALL refuse the report with status 409 and the code claim-lost when it is not.

#### Scenario: Pool lost the sweep purpose
- **WHEN** the pool of the claim changed to the jobs purpose after the claim
- **THEN** the server answers 409 claim-lost, the sweep ends failed and one audit entry is written

#### Scenario: Pool of the namespace with the sweep purpose
- **WHEN** the pool of the claim is a pool of the namespace with the sweep purpose
- **THEN** the server reads the report

### Requirement: Failed sweep closes nothing

When the server refuses a report, the sweep SHALL end failed and SHALL close no finding.

#### Scenario: Cut stream
- **WHEN** the stream ends before the last record
- **THEN** the sweep ends failed and no finding changes
