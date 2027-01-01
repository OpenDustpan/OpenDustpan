## ADDED Requirements

### Requirement: Built-in roles for the break-glass of a gate in error

The server SHALL have the built-in role `gate-breaker` with only `namespace:break-gate-error`, and the built-in role `installation-gate-breaker` with only `installation:break-gate-error`. No other built-in role SHALL hold one of these actions.

#### Scenario: A site administrator has no pass
- **WHEN** a person with only the role `site-administrator` asks for a break-glass pass
- **THEN** the authorizer refuses `namespace:break-gate-error`

### Requirement: Give and take away the break-glass without holding it

A holder of `installation:grant-gate-breaker` on the installation SHALL be able to give and take away the two break-glass actions of a gate in error without holding them. The action SHALL cover no other action of the role. Of the built-in roles, only `site-administrator` SHALL hold it.

#### Scenario: A site administrator grants and revokes
- **WHEN** a site administrator grants `gate-breaker` to a person, and then revokes the grant
- **THEN** the server accepts both changes and writes one audit entry for each

#### Scenario: The refusal names the grant to revoke first
- **WHEN** a site administrator resets the password of a person who holds `gate-breaker`, and holds each other action of that person
- **THEN** the server refuses the reset and names the ID of the grant to revoke first, with its action and its object

#### Scenario: The refusal names no grant when the revoke is not enough
- **WHEN** the person also holds another action that the caller does not hold
- **THEN** the server refuses the reset and names no grant

#### Scenario: The trust of a group that reaches the pass only as a service principal
- **WHEN** a site administrator marks a group as trusted, and its members can act as a service principal that holds `gate-breaker`
- **THEN** the server refuses the change, and the group stays not trusted

#### Scenario: A namespace administrator is refused
- **WHEN** a person with only the role `admin` on a namespace grants or revokes `gate-breaker` on it
- **THEN** the server answers `403` and writes a denied audit entry

#### Scenario: A role with one more action
- **WHEN** a holder of `installation:grant-gate-breaker` grants a role with a break-glass action and an action that the person does not hold
- **THEN** the server refuses the grant and names the action that the person does not hold

### Requirement: A self-grant is marked

The audit entry of a grant to the granter, or to a group with the granter as a member, SHALL hold the change `selfGrant` with the value `true`. The entry of a role update SHALL name the actions that it gives and takes away, and SHALL hold `selfGrant` when its author holds the role and gets an action. The access review SHALL show `selfGranted` for a row whose holder made the grant.

#### Scenario: A site administrator grants to themself
- **WHEN** a site administrator grants `gate-breaker` to themself
- **THEN** the audit entry holds `selfGrant`, and the row of the access review has `selfGranted` with the value `true`

#### Scenario: A site administrator adds the action to an own role
- **WHEN** a site administrator adds `namespace:break-gate-error` to a custom role that they hold
- **THEN** the audit entry names the action in `actionsAdded` and holds `selfGrant`
