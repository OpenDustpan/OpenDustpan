## ADDED Requirements

### Requirement: A refused housekeeping run is never silent

When the authorizer refuses a housekeeping run, the run SHALL write a denial audit entry. When it cannot write that entry, or cannot read the fence that the entry needs, it SHALL return that error with the refusal.

#### Scenario: Denial entry of the blob sweep cannot be written
- **WHEN** the authorizer refuses the blob sweep and the audit log refuses the denial entry
- **THEN** the sweep returns the refusal and the write error, and deletes no blob

#### Scenario: Fence of a reconcile denial cannot be read
- **WHEN** the authorizer refuses a change of the reconcile of jobs and the fence of the namespace cannot be read
- **THEN** the reconcile returns the refusal and the read error, and changes no job

### Requirement: The delete of expired state content needs the blob sweep grant

The delete of the content of expired pending state versions SHALL ask the authorizer for `server:sweep-blobs` on the installation, as the principal of the blob sweep, before it deletes a blob.

#### Scenario: Revoked blob sweep grant
- **WHEN** the grant of `server:sweep-blobs` of the blob sweep principal is revoked and a pending state version expires
- **THEN** the content of the version stays in the blob store and the server writes one denial entry that names the blob sweep principal

#### Scenario: No content to delete
- **WHEN** no expired version has content
- **THEN** the delete asks the authorizer nothing
