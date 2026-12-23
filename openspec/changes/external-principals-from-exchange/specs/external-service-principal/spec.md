## ADDED Requirements

### Requirement: A trust rule makes the principal of an account

A trust rule with the name of a claim SHALL give the exchange the service principal of the account that the claim names. The server SHALL make this principal at the first exchange, with no grant, and SHALL never use an existing principal with a matching name.

#### Scenario: First exchange
- **WHEN** an account exchanges a token for the first time
- **THEN** a service principal of the namespace exists with no grant, the record names the trust rule, and an audit entry exists

#### Scenario: Existing principal with this name
- **WHEN** a service principal with the name of the account exists
- **THEN** the account gets a new principal

#### Scenario: Limit
- **WHEN** the trust rule made 100 principals and a new account exchanges a token
- **THEN** the answer is 401 `trust-rule.no-match`, and the audit log has a denied entry

#### Scenario: Account in two namespaces
- **WHEN** the account has a principal in another namespace
- **THEN** the namespace makes its own principal, and no answer names the other one

### Requirement: The account is active at each exchange

The exchange SHALL read the account in its source by its external ID. It SHALL give no token when the account is not active or the read fails.

#### Scenario: Blocked account
- **WHEN** the source blocked the account
- **THEN** the answer is 401 `trust-rule.no-match`, and the audit log has a denied entry

#### Scenario: Source that does not answer
- **WHEN** the read of the account fails
- **THEN** the exchange gives no token

### Requirement: Automated sources never act as a person

The exchange SHALL never give a person for a token from an automated source. An unknown event source SHALL count as automated.

#### Scenario: Schedule of a person
- **WHEN** a schedule that a person owns sends a token with the ID of this person
- **THEN** the actor is a service principal or a workload, never the person

### Requirement: Classification rules of a namespace

A caller with `namespace:manage-principals` SHALL manage the classification rules of the namespace. Such a rule SHALL label only principals of this namespace.

#### Scenario: Principal of another namespace
- **WHEN** a rule of one namespace matches the username of a principal of another one
- **THEN** this principal does not change
