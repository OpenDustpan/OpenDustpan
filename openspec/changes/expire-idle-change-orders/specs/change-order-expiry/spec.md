## ADDED Requirements

### Requirement: The server expires idle change orders each hour

The server SHALL run the durable schedule `changeorder.reconcile` every hour. For each nonterminal change order that is not `applying` and saw no write for 30 days, the schedule SHALL end the order `expired` within one hour after its idle timeout, unless its namespace authorization refuses the expiry. A newer write SHALL move the idle timeout. An `applying` order SHALL remain `applying`.

#### Scenario: Idle order
- **WHEN** a change order in `planning` saw its last write 30 days ago and its namespace grant allows expiry
- **THEN** the next hourly reconcile ends it `expired`, increments its version, and gives it an empty `expiresAt`

#### Scenario: Recent write
- **WHEN** a change order saw a write 29 days ago
- **THEN** the reconcile keeps its state and writes no expiry entry

#### Scenario: Applying order
- **WHEN** an idle change order is `applying`
- **THEN** the reconcile keeps it `applying` and writes no expiry entry

#### Scenario: Write between list and expiry
- **WHEN** a writer closes or updates an order after the reconcile lists it and before the expiry transaction
- **THEN** the store checks the current order in its transaction, keeps the newer state, and appends no expiry entry

### Requirement: Expiry uses its own authorized housekeeping principal

The server SHALL perform expiry as the built-in service principal `housekeeping:changeorder-expiry`. The role `housekeeping-changeorder-expiry` SHALL hold only `changeorder:expire`, and each namespace-creation transaction SHALL write its stored grant and audit entry. Immediately before each order expiry, the server SHALL authorize that action on the namespace through the stored grants. No installation role, server instance ID, or another housekeeping purpose SHALL substitute for this grant.

#### Scenario: Listed principal and grant
- **WHEN** an operator lists built-in principals and the access review of a namespace
- **THEN** the principal `prn-housekeeping-changeorder-expiry` and its stored grant of `housekeeping-changeorder-expiry` are visible

#### Scenario: Revoked grant
- **WHEN** an operator revokes the grant on one namespace
- **THEN** the reconcile expires no order of that namespace after the refused check, writes one `denied` entry for that namespace in that run, and continues other namespaces

#### Scenario: Authorizer error
- **WHEN** the authorization check returns an error instead of a decision
- **THEN** the server fails closed, expires no order after that check in the namespace, and writes one `denied` entry without driver error text

#### Scenario: Grant revoked during a run
- **WHEN** a grant is revoked after one order expired and before the next order is checked
- **THEN** the earlier commit remains, the next order and all later orders in that namespace stay unchanged, and the run writes one denial entry for the namespace

### Requirement: Every expiry and refusal is attributable

Each successful expiry SHALL append one audit entry in the same transaction as the order write. Each refused check SHALL append one audit entry with outcome `denied`. Every entry SHALL use action `changeorder:expire`, the namespace as object, the change-order ID as object ID, and `housekeeping:changeorder-expiry` as subject. No entry SHALL use `@server`, an instance ID, a title, a description, or a unit name.

#### Scenario: Successful expiry
- **WHEN** the store ends an idle order `expired`
- **THEN** its transaction appends one `success` entry with the housekeeping subject, action, namespace, order ID, revision, and idle days

#### Scenario: Refused expiry
- **WHEN** the namespace grant is revoked or the authorizer cannot decide
- **THEN** the audit log holds one `denied` entry for that refused check with the housekeeping subject and a fixed reason

#### Scenario: Denial entry cannot be written
- **WHEN** the audit append for a refused check fails
- **THEN** the expiry stays unwritten and the run reports the audit failure
