## ADDED Requirements

### Requirement: A lock held past the namespace limit gives a lock.held-too-long notification

The server SHALL check the locks of each namespace once each minute. For each tool lock and each manual lock on a stack or workspace that is older than the namespace setting `lock.heldTooLongLimit`, the server SHALL append a notification of the type `lock.held-too-long` that names the object of the lock, the holder and the age.

#### Scenario: a lock held for 61 minutes with the default limit
- **WHEN** a tool lock on a workspace is 61 minutes old and the namespace has no value for `lock.heldTooLongLimit`
- **THEN** the outbox holds one `lock.held-too-long` notification that names the workspace, the holder, the age `1h1m0s` and the limit `1h0m0s`

### Requirement: One lock gives one notification

The server SHALL append at most one `lock.held-too-long` notification for one lock, on any number of runs and instances. A lock that is released and taken again SHALL start a new count.

#### Scenario: later runs and other instances
- **WHEN** two instances run the check three times each while the same lock stays
- **THEN** the outbox still holds one notification for the lock

#### Scenario: a lock released and taken again
- **WHEN** the lock is released and taken again, and the new lock becomes older than the limit
- **THEN** the outbox holds a second notification with another dedupe key

#### Scenario: a manual lock on a collection
- **WHEN** a manual lock on a collection that covers two stacks is older than the limit
- **THEN** the outbox holds one notification whose object is the collection

### Requirement: The limit is a namespace setting with bounds

The server SHALL declare the namespace setting `lock.heldTooLongLimit`: a Go duration from `1m0s` to `720h0m0s`, default `1h0m0s`, stored in the database layer and applied at the next check. The server SHALL refuse a value outside the bounds, a value that is not a duration, and a value with spaces, and change nothing.

#### Scenario: the default shows with its source
- **WHEN** an administrator reads the settings of a namespace with no value for the key
- **THEN** the item `lock.heldTooLongLimit` has the value `1h0m0s` and the source `default`

#### Scenario: a value outside the bounds
- **WHEN** an administrator sends `{"lock.heldTooLongLimit":"30s"}`
- **THEN** the answer is `400` with the error code `settings.value-invalid` and the value does not change

#### Scenario: a stored value that does not parse
- **WHEN** the effective value of the namespace does not parse at the check
- **THEN** the check sends no notification for that namespace and reports the failure

### Requirement: A row of another namespace gives no notification

The check SHALL refuse an inventory row of another namespace and a manual lock whose object is in another namespace, and send no notification for it in the scope of the namespace that it checks.

#### Scenario: a store answers a row of another namespace
- **WHEN** the inventory answer for namespace `dev` holds a locked unit of `prod`
- **THEN** no notification in the scope of `dev` names the unit of `prod`, and the run reports the refusal
