# groups-roles-grants Specification

## Purpose
Groups, roles, and grants give administrators one model to allow principals to act on collections and units. A grant holds its holder, role, object, creator, and time, and discovery routes show only what the caller may read. Revocation takes effect on the next request, and the access-review export lists each grant. The model does not define sign-in or token issue.

## Requirements

### Requirement: Collection writer scope

When a principal with a writer grant on one collection writes a unit of another collection, the server SHALL answer 403.

#### Scenario: Write outside the granted collection
- **WHEN** a principal with writer on collection A runs pulumi up on a unit of collection B
- **THEN** the server answers 403 and changes nothing

### Requirement: Viewer refusal

When a principal with a viewer grant starts a write update, the server SHALL answer 403.

#### Scenario: Viewer writes
- **WHEN** a viewer runs tofu apply
- **THEN** the server answers 403 and changes nothing

#### Scenario: Viewer reads
- **WHEN** a viewer runs pulumi stack export
- **THEN** the server answers the state

### Requirement: Revocation timing

When a grant ends, the server SHALL refuse the next request that needs that grant.

#### Scenario: Use after revocation
- **WHEN** the grant ends and the same token sends the next CLI request
- **THEN** the server answers 403

### Requirement: Namespace discovery for grant holders

When a principal holds a grant on a collection or a unit in a namespace, the organization and discovery routes of that namespace SHALL answer the principal, as ADR 374 decision 1 says.

#### Scenario: Holder discovers the namespace
- **WHEN** a principal with a grant on a collection reads the entitlement-set of the namespace
- **THEN** the server answers that the namespace exists with its entitlements and names the grant that allowed it

#### Scenario: List stays filtered
- **WHEN** a principal with a grant on collection A lists the workspaces of the namespace
- **THEN** the server shows no unit of another collection

#### Scenario: No grant in the namespace
- **WHEN** a principal with no grant in the namespace reads the organization
- **THEN** the server answers the same 404 with the same body as for an unknown namespace

#### Scenario: Revoked grant
- **WHEN** the grant ends and the same principal sends the next discovery request
- **THEN** the server answers 404

#### Scenario: Unit grant without namespace read in the user route
- **WHEN** a principal holds a unit-read grant in the namespace but no `namespace:read` grant, and reads `/api/user`
- **THEN** the server does not list the namespace in the answer

### Requirement: Access-review export

When a caller with the read-access action asks for the access-review export, the server SHALL answer each grant with holder, role, object, creator and time.

#### Scenario: Export
- **WHEN** an allowed caller asks for the export
- **THEN** each row holds holder, role, object, creator and time

### Requirement: The installation setting for the reach of grants on the installation

The server SHALL have the installation setting `access.installationGrantsReachNamespaces` with the default `true`. With `true`, a grant on `@server` reaches each namespace. With `false`, a grant on `@server` SHALL give only the actions of the operator scope and SHALL NOT give an action inside a namespace, in the decision of an action, in each list of objects and in the access review. A failed read of the setting SHALL deny the decision.

#### Scenario: Setting false denies a namespace action
- **WHEN** the setting is `false` and a caller that holds only a grant on `@server` of a role with a namespace action does that action in a namespace
- **THEN** the server answers 403 that names the action and the kind of the object ("on this namespace"), does not name the namespace, and changes nothing

#### Scenario: Operator action stays allowed
- **WHEN** the setting is `false` and the same caller does an action of the operator scope
- **THEN** the server allows the action

#### Scenario: Grant on the namespace still works
- **WHEN** the setting is `false` and a caller holds a grant on a namespace
- **THEN** the caller does the actions of its role in that namespace only

#### Scenario: Setting false refuses the principal routes for a principal of a namespace
- **WHEN** the setting is `false` and a caller that holds only a grant on `@server` reads, changes, deletes, enables or disables a service principal of a namespace, or lists principals
- **THEN** the server answers 403 that names the action and "on this namespace" for the principal of a namespace, writes one audit entry with the outcome denied, changes nothing, and the list shows only principals of the installation

#### Scenario: Setting false leaves @server out of the token managers of a namespace principal
- **WHEN** the setting is `false` and the export of the grants that reach a service principal of a namespace is read
- **THEN** the export does not name a holder of a grant on `@server` as a manager of its tokens

#### Scenario: Default reaches namespaces
- **WHEN** no one set the setting
- **THEN** the settings API shows the value `true` and a grant on `@server` reaches each namespace

#### Scenario: Two authorizations in one request make one settings read
- **WHEN** one request authorizes two or more actions, or authorizes an action and lists objects, with the setting `false`
- **THEN** the server reads the setting one time for that request, and every decision of the request uses that one value

#### Scenario: A change before the next request is seen
- **WHEN** an operator changes the setting after a request has read it, and a second request then starts
- **THEN** the second request reads the new value, and the server keeps no value across requests

### Requirement: The protected flag of a group names its cause

The server SHALL answer, with the protected flag of a group, one grant that makes the group protected: the grant ID, the action that protects the group, the object of the action and the act-as path to the holder of the grant. The server SHALL answer `null` for a group that is not protected. Of several grants, the server SHALL name the grant with the shortest act-as path, then the lowest grant ID. When this grant gives a sensitive action and a data action, the server SHALL name the sensitive one.
The server SHALL answer the cause only to a caller who may read the grant and each service principal of the act-as path, and SHALL answer `null` with the same protected flag to every other caller.

#### Scenario: A grant of the group makes it protected
- **WHEN** a group holds a grant of `server:manage-access` on the installation and an administrator reads the group
- **THEN** the answer has `protected: true` and `protectedBy` with the grant ID, `server:manage-access`, `@server` and an empty `actAs`

#### Scenario: A group that is not protected
- **WHEN** an administrator reads a group with no grant that protects it
- **THEN** the answer has `protected: false` and `protectedBy: null`

#### Scenario: A caller who may not read the grant
- **WHEN** a caller who holds `server:read-principals` but not `server:read-access` reads a protected group
- **THEN** the answer has `protected: true` and `protectedBy: null`

#### Scenario: The guide lists each sensitive action
- **WHEN** a sensitive action is added to the code
- **THEN** a test fails until the guide lists the action

### Requirement: Job actions in the built-in data roles

The server SHALL give the built-in data roles the job actions as a chain: `viewer` holds `job:read`; `planner` holds the actions of `viewer`, `unit:run-plan`, `job:read-plans` and `job:read-logs`; `writer` holds the actions of `planner`; `maintainer` holds the actions of `writer`, `unit:define-steps` and `namespace:manage-runners`.

#### Scenario: Writer starts a plan
- **WHEN** a person with the role `writer` on a namespace starts a plan job
- **THEN** the authorizer allows `unit:run-plan` on the unit

#### Scenario: Planner cannot apply
- **WHEN** a person with only the role `planner` asks for the start of an apply job
- **THEN** the authorizer refuses `unit:run-apply`

### Requirement: Admin holds the job start actions

The server SHALL classify `unit:run-apply`, `unit:run-destroy` and `unit:write-back` in the data family, so that `admin` holds them.

#### Scenario: Admin starts an apply job
- **WHEN** a person with the role `admin` on a namespace asks for the start of an apply job on a unit of the namespace
- **THEN** the authorizer allows `unit:run-apply` on the unit

### Requirement: Runner and audit actions in the built-in roles

The server SHALL give `server:manage-audit` to `installation-operator` and `site-administrator`. No built-in role SHALL hold `runner:join` or `runner:claim`.

#### Scenario: Site administrator changes the audit checkpoints
- **WHEN** a person with the role `site-administrator` changes the audit checkpoints
- **THEN** the authorizer allows `server:manage-audit` on the installation

### Requirement: Custom roles hold the job start actions

The server SHALL accept `unit:run-apply`, `unit:run-destroy`, `unit:write-back`, `job:read-plans` and `job:read-logs` in a custom role, and SHALL refuse `runner:join` and `runner:claim` in a custom role with `400` and an unknown action.

#### Scenario: Custom role with the apply action
- **WHEN** an administrator creates a custom role that holds `unit:run-apply`
- **THEN** the server creates the role

### Requirement: Blueprint actions in the built-in roles

The server SHALL give `blueprint:read` to each built-in role that holds `unit:read`. Of the roles of a namespace, only `admin` SHALL hold `blueprint:publish` and `blueprint:retire`. A custom role SHALL accept each of the three actions.

#### Scenario: Namespace administrator publishes a blueprint
- **WHEN** a person with the role `admin` on a namespace writes a draft and publishes it
- **THEN** the server answers `200` and then `201`

#### Scenario: Viewer cannot publish
- **WHEN** a person with only the role `viewer` on a namespace publishes a draft
- **THEN** the server answers `403`

### Requirement: The model connection is an operator action

The server SHALL give `server:manage-agent` to `installation-operator` and `site-administrator`, and to no other built-in role.

#### Scenario: Operator stores a model key
- **WHEN** a person with the role `installation-operator` stores a secret item of the model connection
- **THEN** the server answers `201`

#### Scenario: Namespace administrator cannot store a model key
- **WHEN** a person with only the role `admin` on a namespace stores a secret item of the model connection
- **THEN** the server answers `403`

### Requirement: Each action of a served route has a holder

Each action that a served route declares SHALL be held by a built-in role that a person can have, or be an action of each signed-in principal, or have a written reason why no role holds it.

#### Scenario: A new route with an unclassified action
- **WHEN** a route declares an action that no family lists and that has no written reason
- **THEN** a test fails and names the route and the action

### Requirement: A data role on the installation protects its group

When the reach of a group holds, on the installation, a data action that the roles `viewer` and `auditor` do not hold, the server SHALL treat the group as protected. The server SHALL NOT treat a group as protected for a data action on one namespace, or for the data actions of `viewer` and `auditor`. A data action with no decision SHALL protect.

#### Scenario: A writer of the installation
- **WHEN** a group holds `writer` on the installation and an administrator reads the group
- **THEN** the answer has `protected: true`, and `protectedBy` names the grant

#### Scenario: A custom role with one data action
- **WHEN** a group holds a custom role with `unit:read-secrets` on the installation
- **THEN** the group is protected

#### Scenario: A role that only reads
- **WHEN** a group holds `viewer` or `auditor` on the installation
- **THEN** the group is not protected, and the identity provider can add a member

#### Scenario: A role on one namespace
- **WHEN** a group holds `admin` on one namespace
- **THEN** the group is not protected

#### Scenario: The identity provider names the group
- **WHEN** a group claim at sign-in names a group with `writer` on the installation that does not trust the identity provider
- **THEN** the server adds no membership and writes `group-claim:refuse-member`

#### Scenario: A group that the identity provider already fills
- **WHEN** a group with members from the identity provider gets `writer` on the installation
- **THEN** each member stays, and the server refuses the next add by the identity provider

#### Scenario: A token for a member of the group
- **WHEN** a caller whose reach does not cover the group makes a token for a service principal in the group
- **THEN** the server answers 403 with `token.outside-reach` and stores no token

#### Scenario: A new data action
- **WHEN** a data action is added to the code with no decision about protected groups
- **THEN** the action protects a group, and a test fails until somebody decides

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
