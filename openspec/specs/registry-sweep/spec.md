# registry-sweep Specification

## Purpose
The private registry stores staged uploads and content blobs. A staged upload that no publish uses, and a content blob that no release names, use storage for no purpose. The server deletes these files one time each hour, and never a file that a release, a publish or a restore needs. Each delete has an audit entry. This spec does not define the publish checks or the content of a backup.

## Requirements

### Requirement: Staged file sweep

While the registry sweep is due, the server SHALL delete each staged file that is older than 24 hours on the database clock, in every namespace.

#### Scenario: Old staged file removed
- **WHEN** the sweep runs over a namespace with a staged file older than 24 hours
- **THEN** the staged key is gone and the staged delete counter grows by one

#### Scenario: Young staged file kept
- **WHEN** a staged file is 23 hours old
- **THEN** the sweep keeps the file

### Requirement: Unreferenced content sweep

While the registry sweep is due, the server SHALL delete each content blob older than 24 hours that no release row names and that no publish holds, in every namespace.

#### Scenario: Shared blob kept
- **WHEN** one content hash is named by one of two releases that shared it and another hash is named by none
- **THEN** the shared blob stays and the unreferenced blob is gone

#### Scenario: Damaged row keeps its blobs
- **WHEN** a release row does not decode and its text holds a content hash
- **THEN** the sweep keeps the blob

#### Scenario: Fresh unknown key kept
- **WHEN** a content blob that no row names is 1 hour old
- **THEN** the sweep keeps the blob

#### Scenario: Key outside the registry
- **WHEN** a listing gives a key of another namespace or of another feature
- **THEN** the sweep deletes nothing under that key

### Requirement: Publish holds its content

When a publish stores a new release, the server SHALL hold each content blob that the release names from before the copy until the release is stored, and SHALL store the release only while each hold is live.

#### Scenario: Publish before a delete
- **WHEN** a publish holds a content blob and the sweep tries to delete it
- **THEN** the sweep keeps the blob and the release stays readable

#### Scenario: Delete before a publish
- **WHEN** a publish needs a content blob that the sweep deletes now
- **THEN** the publish waits at most 5 seconds, and then answers 503 with the code `registry.publish-busy` and a `Retry-After` header, writes a denied audit entry and keeps the staged files

#### Scenario: Same request after the delete
- **WHEN** the client sends the refused publish again after the delete ended
- **THEN** the publish copies the files again and succeeds with no new upload

#### Scenario: Publish that took too long
- **WHEN** a publish commits its release more than 30 minutes after it took its hold
- **THEN** the server stores no release and answers 503 with the code `registry.publish-busy`

#### Scenario: Restore during a publish
- **WHEN** a restore replaces the data between the hold and the commit of a publish
- **THEN** the server stores no release of that publish

### Requirement: Delete hold expiry

If a delete of the sweep does not report its end, then the server SHALL refuse a publish of the same content for at most 1 hour on the database clock.

#### Scenario: Crash after the start of a delete
- **WHEN** the instance stops after it took the hold of a delete
- **THEN** a publish of the content succeeds after the hold ended

#### Scenario: Failed store delete
- **WHEN** the store delete of a blob fails
- **THEN** the hold stays until it ends, and a later run tries the delete again

### Requirement: Record of each delete

When the registry sweep deletes a blob, the server SHALL append an audit entry in the transaction that allows the delete, before the blob store deletes the blob.

#### Scenario: Entry refused
- **WHEN** the audit entry cannot be stored
- **THEN** the sweep deletes nothing

### Requirement: Resume after takeover

If another instance takes over the sweep run, then the server SHALL resume from the last recorded key and check the claim of the run in the transaction of each delete.

#### Scenario: Takeover mid-run
- **WHEN** an instance stops in the middle of a run and another instance claims it
- **THEN** the new instance continues after the last key and the old instance deletes nothing more

### Requirement: Pause during maintenance, backup and restore

While the installation is in maintenance mode, or while a backup or a restore runs, the server SHALL make no delete in the registry sweep.

#### Scenario: Sweep during restore
- **WHEN** the schedule is due in maintenance mode
- **THEN** no key is deleted and a later run deletes the key

#### Scenario: Restored blob kept
- **WHEN** a restore wrote a blob and its release row, and the sweep runs after maintenance ends
- **THEN** the sweep keeps the blob because a release names it

### Requirement: Store error retry

If the blob store returns an error during a listing, then the server SHALL retry the sweep step with backoff.

#### Scenario: Listing error
- **WHEN** a page of the listing fails
- **THEN** the run retries the page later and deletes no key from the failed page

### Requirement: Paged listing

When a blob store lists more keys than one page holds, the server SHALL visit every key once in the sweep.

#### Scenario: Many keys
- **WHEN** the store holds more than 10000 keys of the registry
- **THEN** the sweep visits each key once and deletes only the keys that the rules allow

### Requirement: Sweep metric

When a registry sweep run completes, the server SHALL expose the staged deleted count, the content deleted count and the last run time for the installation.

#### Scenario: Counters visible
- **WHEN** a run completes with deletions and a run completes with none
- **THEN** the metric shows both counts and the last run time
