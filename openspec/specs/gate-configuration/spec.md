# gate-configuration Specification

## Purpose
Gate configuration covers the routes and the service that store, read, list and delete the gates, the access limits, the approval rules and the approval defaults of a scope. The scopes are a namespace, a collection, a unit and the installation, and the installation holds no approval default. It covers the actions, the fresh sign-in, the versions, the limits and the audit entries of these writes, and the refusal of a gate save while tool locks are held. It does not cover how a gate is evaluated, how an approval is given, or the ownership rules and the path sets.

## Requirements

### Requirement: Approval routes at collection and unit scope

The server SHALL serve list, get, set and delete of approval rules, and get, set and reset of the approval default, at the collection scope and at the by-name unit scope. The read routes SHALL declare `namespace:read-gates`. The write routes SHALL declare `namespace:manage-gates` and SHALL need a fresh authentication.

#### Scenario: List at a collection
- **WHEN** a holder of the read action lists the approval rules of a collection
- **THEN** the server answers the rules stored at that collection only, and no rule of the namespace

#### Scenario: Unit path
- **WHEN** a holder of the read action reads an approval rule of the stack web/prod through the by-name path with the name encoded
- **THEN** the server answers the rule of that unit

#### Scenario: Rule of another scope
- **WHEN** a caller reads the ID of a namespace rule through a collection path
- **THEN** the server answers 404 with code gate.not-found

#### Scenario: No action
- **WHEN** a caller without the manage action saves an approval rule at a collection
- **THEN** the server answers 403 with code access.denied and stores nothing

#### Scenario: Access token write
- **WHEN** a caller with an access token saves an approval default at a unit
- **THEN** the server answers 403 with code mfa.fresh-step-required and the stored default does not change

#### Scenario: Reset without a default
- **WHEN** a manager resets the approval default of a unit that has none
- **THEN** the server answers 204

### Requirement: Versions and limits at the new scopes

A write at the collection or the unit scope SHALL follow the rules of the namespace scope: a missing If-Match uses the stored version, a stale version gives 409 with code gate.version-conflict, a body with an unknown field gives 400, and a scope holds at most 64 approval rules.

#### Scenario: Stale version
- **WHEN** a manager saves an approval rule at a collection with an If-Match that is not the stored version
- **THEN** the server answers 409 with code gate.version-conflict and the rule does not change

#### Scenario: Missing If-Match
- **WHEN** a manager saves an approval rule at a unit with no If-Match header
- **THEN** the server replaces the stored rule, or creates it

#### Scenario: Rule limit
- **WHEN** a manager saves the 65th approval rule of a collection
- **THEN** the server answers 422 with code gate.limit and stores nothing

#### Scenario: Final rule
- **WHEN** a manager saves a rule at a unit with the ID of a final rule of the namespace
- **THEN** the server answers 409 with code gate.final and stores nothing

#### Scenario: Unknown field
- **WHEN** a manager sends a body with the field `scope`
- **THEN** the server answers 400 and calls no store method

### Requirement: Stable unit key for approval rules

The approval rules and the approval default of a unit SHALL stay with the stable unit ID. The by-name path SHALL resolve to the ID inside the request.

#### Scenario: Rename
- **WHEN** a unit with an approval rule is renamed
- **THEN** a read through the new name answers the rule

#### Scenario: Reused name
- **WHEN** a unit is deleted and a new unit gets its name
- **THEN** the new unit has no approval rule

#### Scenario: Unknown unit
- **WHEN** a manager saves a rule for a unit that does not exist
- **THEN** the server answers 404 with code unit.not-found

### Requirement: Audit of a scope write

A write of an approval rule or an approval default at a collection or a unit SHALL write an audit entry in the same transaction. The entry SHALL name the caller, the action and the scope key.

#### Scenario: Audit entry
- **WHEN** a manager saves an approval rule at a collection
- **THEN** the audit log holds an entry with the action `namespace:set-approval-rule` and the scope key of the collection row

#### Scenario: Audit failure
- **WHEN** the audit write fails
- **THEN** the rule does not change

### Requirement: Installation read routes

The server SHALL serve list and get of gates, access limits and approval rules at the installation scope under `/api/dustpan/v1`. The routes SHALL declare `installation:read-gates` on the object `@server`. The service SHALL accept the installation scope for these reads and SHALL read no namespace.

#### Scenario: Installation read
- **WHEN** a holder of the installation read action lists the gates of the installation
- **THEN** the server answers the gates stored at the installation only

#### Scenario: Namespace holder
- **WHEN** a holder of only `namespace:read-gates` lists the gates of the installation
- **THEN** the server answers 403 with code access.denied

#### Scenario: Unknown ID
- **WHEN** a holder of the installation read action reads an ID that is not stored at the installation
- **THEN** the server answers 404 with code gate.not-found

### Requirement: Installation write routes

The server SHALL serve PUT and DELETE of one gate, one access limit and one approval rule at the installation scope under `/api/dustpan/v1`. The routes SHALL declare the action `installation:manage-gates` on the object `@server`, and SHALL need a fresh authentication.

#### Scenario: Installation operator saves a gate
- **WHEN** an installation operator with a fresh sign-in saves a gate at the installation
- **THEN** the server stores the gate and writes an audit entry with the action `installation:set-gate` and the scope `@server`

#### Scenario: Namespace administrator
- **WHEN** a holder of only `namespace:manage-gates` saves a gate at the installation
- **THEN** the server answers 403 with code access.denied and stores nothing

#### Scenario: Reader
- **WHEN** a holder of only `installation:read-gates` deletes an approval rule at the installation
- **THEN** the server answers 403 with code access.denied and the rule stays

#### Scenario: Access token write
- **WHEN** a site administrator with an access token saves an access limit at the installation
- **THEN** the server answers 403 with code mfa.fresh-step-required and the stored access limit does not change

#### Scenario: Stale version
- **WHEN** an operator saves an approval rule at the installation with an If-Match that is not the stored version
- **THEN** the server answers 409 with code gate.version-conflict and the rule does not change

### Requirement: Audit and fence of an installation write

The service SHALL write each installation change with the zero fence and an audit entry with the scope `@server`. The audit action SHALL be `installation:set-gate`, `installation:delete-gate`, `installation:set-access-limit`, `installation:delete-access-limit`, `installation:set-approval-rule` or `installation:delete-approval-rule`.

#### Scenario: Audit action of a namespace
- **WHEN** a namespace administrator saves a gate at a namespace
- **THEN** the audit entry has the action `namespace:set-gate`, and no `installation:` action

### Requirement: Scopes that the service refuses

The service SHALL refuse an approval default at the installation, a blueprint scope, a profile scope and the empty scope with `gate.ErrInvalid`. The store SHALL refuse a write at the installation with the fence of a namespace.

#### Scenario: Installation approval default
- **WHEN** a caller of the service sets an approval default at the installation scope
- **THEN** the service returns `gate.ErrInvalid` and calls no store method

#### Scenario: Wrong fence
- **WHEN** a caller of the store writes at the installation scope with the fence of a namespace
- **THEN** the store returns `gate.ErrInvalid` and stores nothing

#### Scenario: Empty scope
- **WHEN** a caller of the service reads with the empty scope
- **THEN** the service returns `gate.ErrInvalid`

### Requirement: Operator action for installation gates

The action `installation:manage-gates` SHALL be in the operator family (`pkg/access`). No built-in role outside the operator family and the site administrator SHALL hold it. The catalog of actions SHALL list it, and the sensitive-action table of the principals guide SHALL name it.

#### Scenario: Role family
- **WHEN** the built-in roles are listed with their actions
- **THEN** `installation-operator` and `site-administrator` hold `installation:manage-gates`, and `account-administrator` and the namespace roles do not

### Requirement: No signature carry-over route

The server SHALL NOT serve a route for the signature carry-over setting. The binding level replaces the setting.

#### Scenario: No route
- **WHEN** the route table is listed
- **THEN** it has no path with the segment `signature-carry-over`

### Requirement: A limit names a principal and a group by stable ID

The server SHALL send the stable ID of the principal record and the stable IDs of its active groups to the policy engine when it checks an access limit or a gate. A policy text SHALL name a principal and a group by these IDs. The subject of a principal and the name of a group are labels and SHALL NOT match a policy.

#### Scenario: A principal made again does not meet the limit of the old principal
- **WHEN** an administrator deletes a principal that a limit names by ID, and someone makes a principal with the same subject
- **THEN** the limit does not hold for the new principal

#### Scenario: A limit that names the subject names no one
- **WHEN** a limit names a principal by its subject
- **THEN** the limit holds for no principal

#### Scenario: A rename of a group lifts no limit
- **WHEN** an administrator renames a group that a limit names by ID
- **THEN** the group guard allows the rename on the grants check alone

### Requirement: The save refuses a group that does not exist

If the text of an access limit names a group ID that no group has, then the server SHALL refuse the save with the status 422 and the code gate.invalid.

#### Scenario: Unknown group ID
- **WHEN** a caller saves a limit that names a group ID that no group has
- **THEN** the server answers 422 with the code gate.invalid and stores nothing

#### Scenario: A name in place of an ID
- **WHEN** a caller saves a limit that names a group by its name
- **THEN** the server answers 422 with the code gate.invalid and stores nothing

### Requirement: The save refuses a principal that does not exist

If the text of an access limit names a principal ID that no principal has, then the server SHALL refuse the save with the status 422 and the code gate.invalid.

#### Scenario: Unknown principal ID
- **WHEN** a caller saves a limit that names a principal ID that no principal has
- **THEN** the server answers 422 with the code gate.invalid and stores nothing

#### Scenario: A subject in place of an ID
- **WHEN** a caller saves a limit that names a principal by its subject
- **THEN** the server answers 422 with the code gate.invalid and stores nothing

### Requirement: The config service checks the groups of an access limit

The service that saves an access limit SHALL refuse a text that names a group when the caller may not manage groups, for every save path. Without a group check, it SHALL refuse every save of an access limit. A failed decision SHALL answer 503 with the code `gate.unavailable` and an audit entry with the outcome failure.

#### Scenario: A save path that skips the handler
- **WHEN** a caller who may not manage groups saves a limit that names a group through the service directly
- **THEN** the service returns `ErrLimitGroupReach` and stores nothing

#### Scenario: The decision fails
- **WHEN** the access decision fails during the save of a limit that names a group
- **THEN** the server answers 503 with the code `gate.unavailable`, stores nothing, and writes one audit entry with the outcome failure and no denied entry

#### Scenario: No group check is configured
- **WHEN** the service has no group check
- **THEN** each save of an access limit fails with `ErrUnavailable`

### Requirement: The group guard reads the approval defaults

An add of a member to a group whose ID is in the approvers of an approval default SHALL need a site administrator. The refusal SHALL name the scope of the default and the group. A remove, a delete and a rename SHALL NOT be refused for an approval default. A read error of the defaults SHALL refuse the add.

#### Scenario: An add to a group of an approval default
- **WHEN** a caller with only `server:manage-groups` adds a member to a group that the approval default of the namespace acme names by ID
- **THEN** the server answers 403, and the refusal names the approval default of `namespace/acme` and the group

#### Scenario: A remove from a group of an approval default
- **WHEN** the same caller removes a member from that group
- **THEN** the group guard allows the remove on the grants check alone

#### Scenario: The approval defaults cannot be read
- **WHEN** the read of the approval defaults fails during an add of a member
- **THEN** the server refuses the add

### Requirement: A gate save names the held tool locks

The save of a gate at `state.write` SHALL read the tool locks held on the units of its scope. Without `acceptHeldLocks`, a held lock SHALL answer 409 `gate.held-locks`, list each lock with its unit, holder and time, and store nothing. With it, the save SHALL go on and its audit entry SHALL name each lock. A save that would name more than 1000 locks SHALL be refused, so that the entry never hides a lock. A read error SHALL answer 503.

#### Scenario: A lock is held
- **WHEN** a client holds the lock of a workspace and an administrator saves a gate at `state.write` of its namespace
- **THEN** the server answers 409 with the code `gate.held-locks` and the lock of the workspace in `heldLocks`, and stores nothing

#### Scenario: The save accepts the held locks
- **WHEN** the administrator repeats the save with `"acceptHeldLocks": true`
- **THEN** the server stores the gate and the audit entry of the save names the held lock

#### Scenario: A gate at another decision point
- **WHEN** an administrator saves a gate at `change.planned` while a lock is held
- **THEN** the server stores the gate with no flag

#### Scenario: The locks cannot be read
- **WHEN** the read of the held locks fails
- **THEN** the server answers 503 with the code `gate.unavailable` and stores nothing

### Requirement: Create-only writes

When a `PUT` of a gate, an access limit, an approval rule or an approval default has the header `If-None-Match: *`, the server SHALL make the object only if it does not exist. The server SHALL check this in the transaction of the write. The server SHALL refuse each other value of the header, and the header together with `If-Match`.

#### Scenario: The object does not exist
- **WHEN** a manager sends a create-only put of an ID that the scope does not hold
- **THEN** the server stores the object with version 1

#### Scenario: The object exists
- **WHEN** a manager sends a create-only put of an ID that the scope holds
- **THEN** the server answers 412 with code gate.object-exists and the object does not change

#### Scenario: Another request makes the object first
- **WHEN** another request makes the object after the server read that it does not exist
- **THEN** the transaction of the write refuses the put, and the server answers 412 with code gate.object-exists

#### Scenario: Unclear precondition
- **WHEN** a manager sends `If-None-Match` with a version, with more than one value, or together with `If-Match`
- **THEN** the server answers 400 with code request.if-none-match-invalid and stores nothing
