# backup-takeover Specification

## Purpose
A backup survives the loss of the server process that runs it. This spec covers the claim of the backup after a kill, the takeover by another worker, the resume of a partial copy, and the count of claim expiries that the status and the check show. It does not cover the content of a backup, the restore, or the time that the database and the object store need to recover.

## Requirements

### Requirement: ClaimExpiry

When the holder process is killed, the server SHALL make the backup claim available to another worker when its lease expires, 30 seconds after the last successful renewal.

#### Scenario: Holder killed mid-copy
- **WHEN** the suite sends SIGKILL to the holder during a backup of at least 500 MB of blobs and ClaimExpired runs
- **THEN** the backup ends succeeded within the lease period plus 60 seconds and expiryCount is 1

### Requirement: CompleteBackup

When a backup ends succeeded after takeover, the server SHALL report it complete to backup check.

#### Scenario: Check complete backup
- **WHEN** the backup ends succeeded after takeover
- **THEN** backup check reports complete

### Requirement: IdempotentResume

When a survivor resumes a killed backup, the server SHALL write only target bytes that match the backup manifest.

#### Scenario: Partial copy resume
- **WHEN** the holder stops with a partial target copy and ResumeCopy runs on the survivor
- **THEN** the target matches the manifest

### Requirement: SurvivorRetry

When a survivor stops before commit, the server SHALL let the next survivor claim after expiry and commit once.

#### Scenario: Survivor stops during takeover
- **WHEN** the first survivor stops before commit and ReclaimAfterCrash runs
- **THEN** the next survivor claims after expiry and the backup ends succeeded or failed with a reason

#### Scenario: Database gap during renewal
- **WHEN** the database is unreachable during renewal
- **THEN** the holder keeps the claim when a renewal succeeds within 20 seconds of the start of the last successful one, and else it stops its work, and another worker takes over after the holder releases the claim or the lease expires
