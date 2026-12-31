# notifications Specification

## Purpose
The server sends notifications about events to destinations that an operator sets. This capability covers which changes of a job give a notification, what a notification of a job holds and who can receive it. It also covers how a refused redelivery counts against the shared denial limiter. It does not cover the senders or the destination settings.

## Requirements

### Requirement: Repeated redeliver refusals go through the denial limiter

When the server refuses a redeliver at the limit or too soon, it SHALL record the refusal through the shared denial limiter: the first refusal of a key (principal, action, object kind, scope) in the window writes one denied entry, and later refusals of that key are counted and reported with the next entry.

#### Scenario: N identical refusals
- **WHEN** one person sends N redelivers of one delivery that are refused at the limit in one window
- **THEN** the audit log holds one denied entry for them, and the next entry of that key carries a count of N-1

#### Scenario: Another key
- **WHEN** another person, or a delivery of another namespace, is refused in the same window
- **THEN** that refusal writes its own denied entry

### Requirement: A notification row is scoped by the namespace ID
The server SHALL key each notification row by the namespace ID of its
namespace. The rows are the sinks, the sink secrets, the sink references, the
notifications, the sequences, the cursors, the subscriptions and the
deliveries. A row of the installation SHALL keep the scope `@server`. The server
SHALL NOT key a notification row by a namespace name. The namespace name SHALL
stay a label in the API answers, the webhook payload and the chat message.

#### Scenario: A namespace is made again under the same name
- **GIVEN** namespace `shop` with a sink and a subscription
- **WHEN** `shop` is deleted and a new namespace named `shop` is created
- **THEN** the new namespace lists no sink and no subscription, and the old rows keep the old namespace ID and reach no new namespace

#### Scenario: A live namespace keeps its rows
- **GIVEN** namespace `shop` with a sink and a subscription
- **WHEN** a client lists the sinks and the subscriptions of `shop`
- **THEN** both lists hold the rows of `shop`

#### Scenario: The installation scope stays apart
- **GIVEN** a sink of the scope `@server`
- **WHEN** a client lists the sinks of any namespace
- **THEN** the list holds no sink of `@server`

#### Scenario: The answers show the name
- **GIVEN** namespace `shop` with a sink and a subscription
- **WHEN** a client reads the sink or the subscription, and a webhook sink sends a notification
- **THEN** the `namespace` field and the webhook `scope` text are `shop`, not the namespace ID

#### Scenario: The secret scope keeps the name
- **GIVEN** namespace `shop` with a sink that has a sealed value
- **WHEN** the server stores the sealed sink value in the secret store
- **THEN** the secret scope of the value is `shop`; it is the only stored value that keeps the namespace name, and it is not a row key

### Requirement: A reader refuses a scope that is not the live namespace
The server SHALL decide the read of a notification only for a scope whose
namespace ID is the ID of the live namespace of that name. When the namespace
does not exist, or its ID differs from the ID of the scope, the reader SHALL
deny the read and SHALL write one denial entry to the audit log. The reader
SHALL NOT be built without a denial writer.

#### Scenario: A scope holds the ID of an old namespace
- **GIVEN** namespace `shop` was deleted and made again, and a principal holds a grant on the new `shop`
- **WHEN** the principal reads a notification whose scope has the old ID and the name `shop`
- **THEN** the read is denied and one denial entry is written

#### Scenario: The namespace does not exist
- **GIVEN** no namespace named `shop`
- **WHEN** a principal reads a notification whose scope names `shop`
- **THEN** the read is denied and one denial entry is written

#### Scenario: The reader has no denial writer
- **WHEN** the server builds the reader with no denial writer
- **THEN** the build fails with an error

### Requirement: A fence of another namespace writes a denial entry

A write of a notification row with the fence of a namespace other than the namespace of the row SHALL be refused, SHALL change nothing, and SHALL write one denial entry to the audit log, in the scope that the fence names. The SQLite store and the PostgreSQL store SHALL both do this. An append SHALL match a scope by its ID, never by its display name. A staged backup row whose scope is a namespace name and not a namespace ID SHALL make the backup corrupt.

#### Scenario: Fence of another live namespace
- **GIVEN** namespaces `acme` and `other`, and a sink of `acme`
- **WHEN** a write of the sink uses the fence of `other`
- **THEN** the write is refused as an unknown row and one denial entry is written in the scope of `other`

#### Scenario: Append with a renamed scope
- **WHEN** an append names the scope ID of `acme` with another display name
- **THEN** the notification is stored under that ID

#### Scenario: Append with another ID
- **WHEN** an append names the name of `acme` with the ID of another scope
- **THEN** the append is refused with `ErrInvalid` and stores nothing

#### Scenario: Staged row keyed by a name
- **WHEN** a staged notification or subscription has the scope `acme`, the name of a live namespace
- **THEN** the restore check refuses the backup as corrupt

### Requirement: A lock held past the namespace limit gives a lock.held-too-long notification

The server SHALL check the locks of each namespace once each minute. For each tool lock and each manual lock on a stack or workspace that is older than the namespace setting `lock.heldTooLongLimit`, the server SHALL append a notification of the type `lock.held-too-long` that names the object of the lock, the holder and the age. A notification of a lock on a stack or workspace SHALL carry its stable ID, for a tool lock and for a manual lock. A notification of a manual lock on a collection SHALL carry the stable ID of the collection.

#### Scenario: a lock held for 61 minutes with the default limit
- **WHEN** a tool lock on a workspace is 61 minutes old and the namespace has no value for `lock.heldTooLongLimit`
- **THEN** the outbox holds one `lock.held-too-long` notification that names the workspace, the holder, the age `1h1m0s` and the limit `1h0m0s`

#### Scenario: a manual lock on a workspace reaches a person who can read it
- **WHEN** a manual lock on a workspace is older than the limit, and the creator of a matching subscription can read the workspace
- **THEN** the notification has the stable ID of the workspace, and the subscription gets it

#### Scenario: a manual lock on a collection needs the read of the collection
- **WHEN** a manual lock on a collection is older than the limit, and the creator of a matching subscription has `namespace:read` and no `collection:read` on the collection with that stable ID
- **THEN** the subscription does not get the notification, and the audit log holds a denied entry with the action `collection:read`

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

### Requirement: A job gives a notification for each state that a person acts on

When a job enters the state running, awaiting-approval or a terminal state, the server SHALL append one notification of the type of that state in the scope of the namespace of the job. The append SHALL be in the transaction of the change. A state that no person acts on SHALL give none.

#### Scenario: A job starts and ends
- **WHEN** a runner claims a job and the job succeeds
- **THEN** the outbox holds one `job.started` and one `job.succeeded`, and each names the job and the stable ID of the workspace or stack

#### Scenario: A job waits for approval
- **WHEN** a job enters awaiting-approval, at its create or later
- **THEN** the outbox holds one `job.awaiting-approval` with the severity `warning`

#### Scenario: A default approval is added to a queued job
- **WHEN** the server adds the default approval of a namespace to a queued job
- **THEN** the outbox holds one `job.awaiting-approval`

#### Scenario: Each other end
- **WHEN** a job fails, is canceled, is rejected, expires or is blocked
- **THEN** the outbox holds one notification of the type of that state

#### Scenario: A final state version closes a job
- **WHEN** the final state version of a unit closes a job that awaits it
- **THEN** the outbox holds one `job.succeeded` with the subject `@server`

#### Scenario: The change rolls back
- **WHEN** the change of a job fails, for example on a stale fence or a failed audit append
- **THEN** the outbox holds no notification of the change

#### Scenario: The append fails
- **WHEN** the outbox refuses the append
- **THEN** the change of the job fails and the job keeps its state

### Requirement: A job gives one start and one notification for each wait

The server SHALL keep at most one `job.started` and one terminal notification for each job. It SHALL append a new `job.awaiting-approval` for each time that the job starts to wait.

#### Scenario: Another runner takes over
- **WHEN** a second runner claims a job that already ran
- **THEN** the outbox holds no second `job.started`

#### Scenario: A job waits a second time
- **WHEN** a job that was approved needs approval again
- **THEN** the outbox holds a second `job.awaiting-approval`

### Requirement: A job notification holds no text of a tool

A notification of a job SHALL hold names, IDs, the operation, the purpose and the state only. It SHALL NOT hold the reason of the state, a log, a plan or a secret value.

#### Scenario: The reason holds a secret
- **WHEN** a job fails with a reason that holds a secret
- **THEN** no field of the notification and no webhook body holds the reason

### Requirement: A notification that the creator cannot read is skipped alone

When it routes the notifications of a scope, and before each attempt, the server SHALL check that the creator of each active subscription holds the read action and the action to manage notifications on the scope. When the creator lost one of them, the server SHALL suspend the subscription. When the creator holds both and cannot read the notification, the server SHALL skip that delivery only, SHALL record it as `skipped` and SHALL keep the subscription active.

When an IP allowlist refuses the check, because the server has no client address, the server SHALL send nothing. The reason of a suspended subscription and the denied entry SHALL then name the IP allowlist and not lost access. An IP allowlist SHALL suspend no subscription when the server routes a notification.

#### Scenario: The creator cannot read one workspace
- **WHEN** a delivery is pending, and its creator loses the read access to the workspace of the notification
- **THEN** the delivery is `skipped`, the subscription stays `active`, and the next notification of another workspace is sent

#### Scenario: The creator cannot manage notifications
- **WHEN** a delivery is pending, and its creator loses `namespace:manage-notifications`
- **THEN** the subscription is `suspended` and the server sends nothing

#### Scenario: No delivery is pending
- **WHEN** the creator of an active subscription loses `namespace:read`, no delivery is pending, and a notification of the namespace arrives
- **THEN** the subscription is `suspended`, and the outbox holds one `subscription.suspended` notification

#### Scenario: The namespace has an IP allowlist and no delivery is pending
- **WHEN** the namespace has an IP allowlist, a notification arrives, and the list is deleted later
- **THEN** the subscription stays `active`, and it sends the next notification after the delete

#### Scenario: The namespace has an IP allowlist and a delivery is pending
- **WHEN** the server attempts a pending delivery of a namespace with an IP allowlist
- **THEN** the server sends nothing, and the subscription is `suspended` with a reason that names the IP allowlist

#### Scenario: The server cannot decide at the route
- **WHEN** the check of one creator fails, and the notification does not match the subscription of that creator
- **THEN** no subscription is suspended, and the other subscriptions get the notification

### Requirement: Access to a job notification follows the stable ID of its unit

Before each send, the server SHALL check that the creator of the subscription can read the unit with the stable ID in the notification and can read the jobs of that unit. It SHALL NOT use the name of the unit for this check, and it SHALL refuse a notification of a unit with no stable ID.

#### Scenario: Another unit has the name now
- **WHEN** a workspace is deleted, a new one gets its name, and a job of the old one ends
- **THEN** a creator who can read only the new workspace gets no notification of the job

#### Scenario: The creator cannot read jobs
- **WHEN** a job of a workspace ends, and the creator of the subscription has `unit:read` and no `job:read` on the workspace
- **THEN** the server sends nothing, and the audit log has a denied entry with the action `job:read`

### Requirement: A person rotates the signing key of a webhook destination

The server SHALL let a caller with `namespace:manage-notifications` add a second signing key to a webhook destination and delete one of two keys. The server SHALL make the key, answer its value once, in the answer of the add, and write one audit entry that names the key by its ID for each change. A read SHALL list the IDs of the keys and no value.

#### Scenario: Add and delete
- **WHEN** a person adds a second key and then deletes the first
- **THEN** each request between the two changes has one signature of each key, and each later request has one signature of the new key

#### Scenario: A third key
- **WHEN** a person adds a key to a destination that has two
- **THEN** the answer is `409 sink.signing-key-limit` and nothing changes

#### Scenario: The only key
- **WHEN** a person deletes the only key of a destination
- **THEN** the answer is `409 sink.signing-key-last` and nothing changes

#### Scenario: Not a key of the destination
- **WHEN** a person deletes the ID of the URL item, or of a key of another destination
- **THEN** the answer is `404 sink.signing-key-not-found` and nothing changes

#### Scenario: A replay
- **WHEN** a request repeats an add with the same `Idempotency-Key`
- **THEN** the answer is 409 with the ID of the key and without its value, and no other key is made

### Requirement: A rotation keeps each approved subscription

A change of only the signing keys of a webhook destination SHALL suspend no subscription and SHALL skip no pending delivery. A new URL or a new host, and a new access token of a chat destination, SHALL suspend and skip as before.

#### Scenario: Deliveries wait during a rotation
- **WHEN** a destination has pending deliveries and a person adds or deletes a signing key
- **THEN** the subscriptions stay active and the deliveries stay pending

#### Scenario: A rotation during a send
- **WHEN** the keys change after the access check of an attempt and before its send
- **THEN** the send goes out with the new keys

#### Scenario: A new URL during a send
- **WHEN** the URL changes after the access check of an attempt and before the server reads the destination
- **THEN** the server sends nothing to the old URL or to the new URL, and the delivery is skipped, also when the creator approves the new URL at once

#### Scenario: A subscription that moved away and back
- **WHEN** a delivery to a destination is pending, its subscription moves to another destination, the URL of the first destination changes, and the subscription moves back
- **THEN** the delivery is skipped, and nothing goes to the new URL

#### Scenario: A new URL while the server routes a notification
- **WHEN** the server reads the subscriptions for a notification and the URL changes before the server stores the delivery
- **THEN** the server stores no delivery from the old subscription and routes the notification again, also when the creator approves the new URL at once

#### Scenario: A key and the URL change together
- **WHEN** one write changes the URL and a signing key
- **THEN** the subscriptions suspend and the pending deliveries skip

#### Scenario: A deleted key
- **WHEN** a delivery waits for its next attempt and a person deletes a key
- **THEN** the next attempt has no signature of that key

### Requirement: The administrators learn of each change of a signing key

Each write that adds or deletes a signing key of a webhook destination SHALL append one `sink.signing-key-changed` for the administrators of the scope in the same transaction. The notification SHALL name the key by its ID and SHALL hold no value. The server SHALL send it only through a subscription whose creator can manage the notifications of the scope.

#### Scenario: Add and delete
- **WHEN** a person adds a key and deletes another
- **THEN** the outbox holds one notification for each change, with the ID of the key and the person who made it

### Requirement: A person sees the host before and after a redelivery

The delivery history SHALL show the current host of the destination for each delivery that can be sent again. The answer of an accepted redelivery SHALL show the delivery and the same host. The server SHALL show only the host and never another part of the URL. A delivery to an address SHALL show no host.

#### Scenario: The URL changed and the creator approved it
- **WHEN** a delivery stopped, the URL of its webhook destination changed, and the creator resumed the subscription
- **THEN** the history shows the new host for the delivery, and the answer of the redelivery shows the same host

#### Scenario: A delivery that cannot be sent again
- **WHEN** a delivery is pending or has no redeliveries left
- **THEN** the history shows no host for it

#### Scenario: An email destination
- **WHEN** a stopped delivery went to an email destination
- **THEN** the history shows no host and no address for it

#### Scenario: A deleted destination
- **WHEN** the destination of a stopped delivery was deleted
- **THEN** the history shows the delivery with no host
