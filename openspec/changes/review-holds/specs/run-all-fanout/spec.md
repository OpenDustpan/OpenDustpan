## ADDED Requirements

### Requirement: fan-out-apply-waits-for-review

No apply job of a change order that discovery made SHALL start before an eligible approver approves the current revision and a person asks for the apply with `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/apply` and the digest of that revision.

#### Scenario: The plans end and nothing applies
- **WHEN** the plan jobs of 3 units of a discovery change order end
- **THEN** no apply job exists, the provider gets no apply call and no unit has a new state version.

#### Scenario: An apply before the approval is refused
- **WHEN** a person asks for the apply of a discovery change order that is not `approved`
- **THEN** the server answers 409 for `changeorder.ErrNotApproved`, starts no apply job and writes the audit entry of the refusal.

#### Scenario: An apply with an old digest is refused
- **WHEN** revision 2 is attached after the approval of revision 1, and a person asks for the apply with the digest of revision 1
- **THEN** the server answers 409 for `changeorder.ErrPlanChanged` and starts no apply job.

#### Scenario: The apply after the approval
- **WHEN** an eligible approver approves revision 1 and a person asks for the apply two times with its digest
- **THEN** the server starts one apply job for each unit whose plan has a change.

### Requirement: discovery-token-cannot-review-or-apply

The token of a discovery job SHALL NOT approve, ask for the apply or start an apply job.

#### Scenario: The token calls the review and apply routes
- **WHEN** the token of a running discovery job calls the reviews route with `approve`, the apply route, and the jobs start route for an apply job of a unit of its change order
- **THEN** each call gets 403 with the missing action, no signature and no apply job exists, and each call writes an audit entry with the outcome `denied`.

### Requirement: requester-cannot-self-approve

The requester of a discovery job is the author of its change order and SHALL NOT approve it.

#### Scenario: The requester approves
- **WHEN** the requester of the discovery job approves revision 1
- **THEN** the server answers 403 for `changeorder.ErrSelfApproval`, stores no signature and writes the audit entry of the refusal.
