## ADDED Requirements

### Requirement: fan-out-audit-cause

The store SHALL write a cause block in the audit entry of each plan job and each apply job of a change order that a discovery job made: the change order ID, the revision, the discovery job ID, the stable ID of the requester, a copy of the subject of the requester and the reason `terragrunt run-all fan-out`. The store SHALL read these values from the change order row of the origin of the job, in the transaction of the entry. The cause block SHALL be in the hash of the entry.

#### Scenario: The audit entry of an apply job shows the cause
- **WHEN** a discovery job made a change order and its apply job for unit `a` ends
- **THEN** `GET /api/audit/entries/{sequence}` of that job entry shows `cause` with the change order, the revision, the discovery job, the requester ID, the requester subject and the reason `terragrunt run-all fan-out`.

#### Scenario: A changed cause fails the chain check
- **WHEN** one cause field of a stored entry changes
- **THEN** `GET /api/audit/check` reports that entry.

### Requirement: fan-out-history-cause

The unit context SHALL show a cause on each history item of a plan job or an apply job of a change order that a discovery job made. The reader SHALL join the job of the item, its origin and its change order at read time. The server SHALL store no second copy of the cause for history.

#### Scenario: The history item of an apply shows the cause
- **WHEN** the apply job of unit `a` made a state version
- **THEN** `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/context` shows the history item with `cause` and the change order, the revision, the discovery job, the requester ID and the reason.

### Requirement: cause-from-server-only

No client SHALL set a cause. The job start request SHALL have no `cause` field, and the server SHALL refuse a request that sends one.

#### Scenario: A forged cause is refused
- **WHEN** a client sends `POST /api/dustpan/v1/namespaces/{namespace}/jobs` with a `cause` field
- **THEN** the server answers 400 with `request.body-invalid`, starts no job, and writes an audit entry with the outcome `failure` and no cause.

#### Scenario: A partial cause is refused
- **WHEN** the store builds a cause with an empty discovery job ID
- **THEN** `audit.NewFanOutCause` fails with `audit.ErrInvalidCause`, and the store writes no entry with a partial cause.

### Requirement: cause-stable-ids

The cause SHALL name the change order, the jobs and the requester by stable ID. The subject copy in the audit entry SHALL be a label written once with the entry.

#### Scenario: A rename and a removal keep the cause
- **WHEN** the workspace of unit `a` is renamed and the requester is removed after the apply
- **THEN** the audit entry shows the same IDs and the subject of the write time, and the history item shows the same IDs.

#### Scenario: A retry names the new revision
- **WHEN** the developer attaches revision 2 after a failure and its apply jobs run
- **THEN** their causes name the same change order and discovery job, and the revision 2.

### Requirement: no-cause-outside-fan-out

An audit entry or a history item of a job with no origin, of a job of a change order with no discovery job, or of the discovery job itself SHALL have no cause.

#### Scenario: A job of a change order without discovery
- **WHEN** an apply job of a change order that a person attached ends
- **THEN** its audit entry and its history item have no `cause` key.

#### Scenario: The discovery job
- **WHEN** a discovery job ends
- **THEN** its audit entries have no `cause` key.
