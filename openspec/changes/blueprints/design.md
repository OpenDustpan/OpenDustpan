## Context

Self-service request path for milestone 6 step 1. Main has the domain of requests in `internal/selfservice`, the quota port in `internal/quota`, and the blueprint routes. Task 2.1 of this change adds the SQL store for requests. The later tasks add the request service, the unit adapters and the request routes.

## Decisions

1. **Use the domain on main.** The change adds no package under `pkg/`. The request service is `internal/selfservicesvc/requests.go`. It uses the types and ports of `internal/selfservice` (`BlueprintStore`, `UnitTx`, `UnitRemover` and `Store` in `ports.go`) and the quota port of `internal/quota` (`counter.go:86`, `:120`).
2. **One SQL store for requests.** Each dialect gets tables for the requests and the revisions in its one schema file. The adapter of `selfservice.Store` writes the request, the revision, the unit, the quota and the start operation in one transaction, as the comment of its method `Submit` states. It runs `selfservicetest.Run`. The section "Contract" gives the tables.
3. **Inputs checked at the boundary.** The handler reads at most `MaxDocumentBytes` of document (`document.go:21`). `ParseDocument` refuses unknown fields. The service runs `CheckAnswers` (`check.go:96`) against the pinned blueprint version. A failure answers 422 with each failure of the `CheckError`.
4. **Quota in the submit transaction.** The service builds the `QuotaWrite` from the quota rules of the blueprint version. The store reserves, then records, through the `quota.Tx` of its transaction. A `quota.ExceededError` becomes a failure with the code `quota` and answers 422.
5. **The unit before the job.** The durable operation `self-service.start` (`KindStart`) makes the unit with `Store.Change` (decision 18), then starts the job through `job.Service` with `StartRequestFor`. Its start key is `Revision.Key`, which has a random part (see "Restore"), so a retry gives one unit and one job. It does nothing for a revision that is terminal.
6. **Settle or release.** The durable operation `self-service.quota` (`KindQuota`) settles the reservation of an applied create, and of another terminal create whose unit has state. It releases the reservation of each other terminal create.
7. **Idempotent submit.** The submit route requires Idempotency-Key. The same key and body return the same revision. The same key and another body answer 409 with `request.idempotency-key-reused`.
8. **Rules that the server cannot check fail closed.** ADR 228 decision 1 (owner) says that Expr never decides whether a change may go on. So the service runs no `validate` rule, no `policy` rule and no quota rule with an expression. It also has no adapter that reads the outputs of other units for a choice. A submit to a version with one of these gets a failure with the NEW code `rule-unsupported`, which names the input or the rule. The change `turn-blueprint-rules-catalog-into` replaces the rules with gates and lifts the refusal. A choice with a fixed list of values is checked. `unitName` is a value, so Expr computes it.
9. **The order of a submit.** The document. The kind of the caller and the texts: the reason of the submit, a job token, the channel, the agent reference, the break-glass. The read of the stored request. The actions of the operation. The runner pool, the revision in flight, the blueprint version, the checks of the document, the freeze, the groups of the requester, the home, the unit name. Then the write with the quota. No answer about the request, the blueprint or the pool comes before the check of the actions. A denial has one text.
10. **Read by ID.** NEW method `GetByID` of `selfservice.Store`, because the read route names the request by its ID. The namespace is a condition of the query, and the store and the service check it again. A read needs `self-service:read` on the unit, or `self-service:request` on the blueprint before the unit exists. A list checks the same action for each request and returns only the requests that pass (ADR 117 decision 4). A removed request takes no place in the page, and no cursor names it. The field `Partial` says that the list can lack requests: the server removed one, or the caller has no `self-service:read` on the namespace. So a caller with no action gets one answer with and without requests, and the audit log gets one denial. A list with no request that can lack one writes a denial, and each other list that succeeds writes no entry. If a damaged row stops the list of a caller with no `self-service:read` on the namespace who can read nothing so far, the answer is the same empty list, and the audit log gets a `failure`. For each other caller, a damaged row fails the list. A list checks at most `MaxRequests` requests, and reads the store at most 11 times. So the adapter of the wiring reads the grants of the caller one time for a list. The time of a list can tell roughly how many requests a namespace has. This is accepted: the time names no request. Each refused read by ID has one text. A damaged row is a fault of the server and has its own answer, also before the check of the actions of a read by ID, because the object of the check comes from the row.
11. **The ID of a reservation is random.** The store gives the ID of a new request after the service makes the reservation, so the ID of a reservation is not the revision key. The revision keeps it. This differs from ADR 115 decision 5, which uses `<request ID>/<revision>`. A retry of the submit is safe through the Idempotency-Key and through the rule of one revision in flight.
12. **One tool for the life of a unit.** A submit that pins a version for another tool than the one of the unit gets a failure with the NEW code `tool`.
13. **Each create checks the unit name.** A create after a destroy or a failed create keeps the stored name, and another unit can have the name by then. The check gets the unit of the request, because a failed create can leave it.
14. **Two quota rules with one scope.** Such rules have one key. The counter compares each rule with the usage in its own window, and counts a submit one time for the key.
15. **The audit entry of a submit.** It names the agent, the stable ID of the unit, the request, the operation, the blueprint version and the names of the changed inputs, also when the server refuses the submit. An entry says only what the service knows at the refusal. Before the read of the stored request, it has the `ensure` of the document in place of the operation, and its object is the blueprint. Before the read of the applied revision, it has no changed inputs. The number of the revision is in the entry of an accepted submit only, because a refused submit makes no revision. A refusal of the call is `denied`. A fault of the server is `failure`, also a damaged row. An agent reference that an entry cannot hold is left out, and the reason says so. For an accepted submit with a break-glass, the reason of the entry is the one of the break-glass. For a refused one, it is the reason of the refusal, and the reason of the break-glass is the change `break-glass-reason`. The reason of the submit is the change `submit-reason` in both cases, and in each refused submit with no break-glass. A document that is not valid names no object and has no entry.
16. **A retired version and a failed create.** Only an applied revision keeps a retired version. After a first create that failed, nothing is applied, so a new submit counts as a new request, also when the failed create left a unit.
17. **Error codes.** NEW codes in `internal/errcode/catalog_selfservice.go`: `self-service.check-failed` (422), `self-service.request-in-flight` (409) and `self-service.request-not-found` (404). A missing blueprint keeps `self-service.blueprint-not-found` (`catalog_selfservice.go:8`).
18. **The unit and its record in one transaction.** The start operation makes the unit with `Store.Change` and `RevisionChange.Provision`, not with a port of its own. The store makes the empty stack or workspace, puts it in its collection, appends the audit entry of the create and sets the unit of the request, all in the transaction of the change. A server that stops before the commit leaves no unit, no entry and no record. A second run with the same read gets `ErrConflict`. A second run with a new read finds the unit on the request and makes none. When a person deleted that unit, the second run gets `ErrUnitDeleted` and makes none: the deleted unit would be left with no request, and a restore could bring it back. The column `unit_revision` of the request holds the last revision that got the unit, or that took it over at its submit, so the store can tell this case from a unit of the time before. The same rule refuses a change that records another unit, and an update or a destroy never moves from a deleted unit to another one. So one revision never gets two units. The next create makes a new unit in place of the deleted one. Until then, the request keeps the ID of the deleted unit. If a person restores that unit before the next create makes one, the request has its unit again. If a person restores it later, no request owns it, as for a unit that a CLI made. The person sees both units in the collection and can delete one. If the restored unit has the old name when the request needs a new unit again, the create gets `ErrUnitName` until a person deletes or renames that unit. So the create is idempotent by the request, as ADR 110 decision 6 says. The rule is in the store and not in `UnitTx`, because only the store knows the unit of a request. The store takes `Provision` only for a create in flight, for the unit name, the blueprint and the version of its revision, and never next to `Unit`.
19. **The store writes the units of both tools.** `selfservicestore.MakeUnit` has the rules one time for both dialects, and each dialect gives the row writes that its tools already have. So a unit of a request gets the same inventory entry, sharing rule and check of a namespace lock as a unit that the tool makes. On PostgreSQL the transaction takes the lock of the scope `@server` first, then the namespace row, as each other create of a unit in a collection does. A unit with no collection or with no audit entry is refused. The entry must say that this unit was made in this collection. A manual lock on the namespace refuses a new workspace, as for each other create of a workspace. A stack has no such check on main, so a request has none for a stack.
20. **The blueprint names the collection by its stable ID.** NEW field `collectionID` of the blueprint document. ADR 61 decision 5 says that a blueprint names its collection directly, and that placement rules apply only to units that a CLI makes. So a request never uses a placement rule. The author names exactly one collection. ADR 51 decision 9 makes the collection an option of the blueprint: a choice of the requester from a list that the blueprint gives, and the option that stops a later move of the unit, are not built.
21. **The check of the collection at the publish.** The author needs `collection:read` on the collection, and the namespace of the blueprint must have it. The answer has one text for a collection that does not exist and for one that the author cannot read, and only the audit entry tells the two apart: it has the ID of the collection, its name when the server found it, and the reason. The check gives nobody the right to make a unit: the requester needs `collection:create-unit` at the submit. A write of a draft checks only the form of the ID, so it tells nothing about a collection. The description of one version has the name of the collection only for a caller who can read it.
22. **A blueprint with no collection.** It can be published, because the field is an option (ADR 51 decision 9). Each description of such a version has the warning `no-collection`. A create from it is refused, because each unit is in exactly one collection (ADR 51 decisions 4 and 5).
23. **The lookup by ID reads the list of the namespace.** The port `Collections` of the service gets the name for an ID. The adapter in `pkg/dustpan` reads the collections of the namespace and compares the IDs, so it finds no collection of another namespace and adds no method to the store port. The cost of a publish and of a read of one version grows with the number of collections of the namespace.
24. **The right to make the unit.** A requester needs `self-service:request` on the blueprint and `collection:create-unit` on its collection. So a person who can publish a blueprint cannot give others a way into a collection. The submit checks both, and the start operation must check both again (task 2.3), because a grant can end in between. The submit checks the collection for each create, also for a request that has a unit, because only the store knows whether someone deleted that unit. An update and a destroy make no unit and need no action on the collection. The check comes before the check of the unit name, so a requester without the action does not learn which names are in use.
25. **The refusal names the missing action.** It names the collection only to a requester who can read it. A requester who cannot read it gets one answer for a missing action, a deleted collection, a collection of another namespace and an ID that is not valid: the namespace does not have the collection of the blueprint, or the requester needs `collection:create-unit` on it. The type, the code and the text are equal, so the answer does not tell that the collection exists. The same two checks of the authorizer run in each case, so the time does not tell it either, apart from the lookup of the collection. A requester who can read each collection of the namespace gets the exact reason when the collection is gone. The audit entry tells the cases apart: it has the ID, the reason, and the name when the server found the collection. A blueprint with no collection is a failure with the NEW code `collection`, because the blueprint itself says that. The exact reason for a collection that is gone has the same code.

## Contract

The tables of each dialect. A time is Unix milliseconds. `text` is TEXT in both dialects. `integer` is INTEGER in SQLite and `bigint` in PostgreSQL. Each column is NOT NULL.

`self_service_requests`:

| Column | Type | Meaning |
| --- | --- | --- |
| `id` | text | Primary key: `req-` and 1 to 64 lowercase letters and digits |
| `namespace_id` | text | Foreign key to `namespaces (id)` |
| `blueprint`, `name` | text | The reference of the request in the namespace |
| `home_json` | text | The home, as JSON |
| `ensure` | text | Empty before the first applied revision, else `present` or `absent` |
| `unit_name` | text | The unit name of the first submit. It never changes. |
| `unit_tool`, `unit_id` | text | The unit by its stable ID. Both are empty before the unit exists. |
| `unit_revision` | integer | The number of the last revision that got the unit or took it over, or 0 for no unit. At most `last_revision`. |
| `quota_scopes_json` | text | The scopes of the quota keys, as a JSON list. The namespace, the blueprint and the kind `units` come from the request. |
| `last_revision` | integer | The number of the last revision, from 1 |
| `applied_revision` | integer | The number of the last applied revision, or 0. At most `last_revision`. |
| `version` | integer | Grows on each write, from 1 |
| `created_at_ms`, `updated_at_ms` | integer | Times |

Keys and indexes: UNIQUE (`namespace_id`, `blueprint`, `name`). Index `self_service_requests_namespace_id` on (`namespace_id`, `id`). Unique index `self_service_requests_unit` on (`unit_id`) where `unit_id` is not empty, so one request owns a unit.

CHECK constraints: `ensure` is empty, `present` or `absent`. `last_revision` and `version` are at least 1. `applied_revision` is 0 to `last_revision`. `unit_tool` and `unit_id` are both empty or both set. `unit_revision` is 0 to `last_revision`, and it is 0 only when `unit_id` is empty.

`self_service_revisions`:

| Column | Type | Meaning |
| --- | --- | --- |
| `request_id`, `number` | text, integer | Primary key. `request_id` is a foreign key to `self_service_requests (id)`. The namespace comes from the request. |
| `origin` | text | `api` or `git` |
| `state` | text | One of the 12 states of `selfservice.RevisionState` |
| `operation` | text | `create`, `update`, `destroy` or `none` |
| `blueprint_version` | integer | The pinned version, equal to the pin of the document |
| `git_commit` | text | The commit of a revision from git, else empty |
| `job_id`, `job_version` | text, integer | The job, or empty and 0 |
| `submitted_by`, `agent`, `reason` | text | History text |
| `reservation_id` | text | The quota reservation, or empty |
| `key_id` | text | The random part of the start keys of the revision: 1 to 64 lowercase letters and digits |
| `deadline_at_ms` | integer | The deadline |
| `document_json` | text | The document, at most 64 KiB |
| `record_json` | text | The break glass, the combined decision, the engine decisions, how the revision was applied, the failures and the quota usage, as JSON, at most 1 MiB |
| `created_at_ms`, `updated_at_ms` | integer | Times |

Indexes: unique index `self_service_revisions_in_flight` on (`request_id`) for the states that are not terminal, so a request has one revision in flight. Index `self_service_revisions_reservation` on (`reservation_id`) where it is not empty.

CHECK constraints: `origin`, `state` and `operation` have one of their values. `number` and `blueprint_version` are at least 1. `job_version` is at least 0. `key_id` is not empty.

Byte limits, which the store checks on each write and each read:

| Value | Limit |
| --- | --- |
| Unit ID, commit, job ID, submitter, agent, reservation ID, and each quota scope | 64 KiB |
| `reason` | 64 KiB. The store keeps the start of a longer reason, with the mark ` [cut]` (`selfservice.ClipReason`). A refusal would keep the revision in flight. For the same reason, U+FFFD replaces each NUL and each part that is not UTF-8. |
| Failures of the end of a revision | 64 KiB of JSON (`selfservice.ClipFailures`): a message has at most 4 KiB, an input and a code 1 KiB each. The store cleans and cuts them as it does a reason. When the list is too long, its last failure has the code `cut` and counts the failures that are not in the list. |
| `home_json` | 16 KiB |
| `quota_scopes_json` | 64 KiB |
| `document_json` | 64 KiB (`MaxDocumentBytes`) |
| `record_json` | 1 MiB. A submit has at most 948 KiB. The rest is room for the failures of the end (64 KiB) and for how the revision was applied (12 KiB). |

The store. `S` is `*sql.Tx` in SQLite and `pgx.Tx` in PostgreSQL:

```go
type SelfServiceUnits func(tx S) selfservice.UnitTx

func (s *Store) SelfServiceRequests(units SelfServiceUnits) selfservicestore.RequestStore
```

Both dialects use one set of rules in `internal/store/selfservicestore`. Each dialect gives it the transactions and the SQL:

```go
// RequestRunner opens the transactions. Write checks the installation state and
// the fence first, and the writes of one namespace run one at a time.
type RequestRunner interface {
	Write(ctx context.Context, fence namespace.Fence, fn func(RequestTx) error) error
	// WriteUnit is Write for an fn that can make a unit. It first takes each lock
	// that a create of a unit needs.
	WriteUnit(ctx context.Context, fence namespace.Fence, fn func(RequestTx) error) error
	Read(ctx context.Context, fn func(RequestTx) error) error
}

// RequestTx is one transaction on both tables.
type RequestTx interface {
	RequestReader   // Now, Request, RequestOfUnit, Requests, Revision, CountRequests, CountInFlight
	ReferenceReader // ReservationUsed, VersionExists, UnitExists
	RequestWriter   // InsertRequest, UpdateRequest, InsertRevision, UpdateRevision, Quota, Provision, Start, Append
}

// ListQuery is a checked ListFilter. An empty field selects each request.
type ListQuery struct {
	Namespace, Blueprint, UnitID, After string
	States                              []string
	Limit                               int64
}
```

Two writes run in a transaction of another store. Each one gets a narrow view:

```go
// RestoreTx is the transaction that puts restored data live.
type RestoreTx interface {
	RequestTx
	InFlight(ctx context.Context) ([]InFlightRow, error)
}

func EndRestored(ctx context.Context, tx RestoreTx, restore string) error

func NewStateMarker(tx RequestTx, fence namespace.Fence) StateMarker
```

`Extend` of the port takes audit entries, as `Submit` and `Change` do:

```go
Extend(ctx context.Context, d DeadlineChange, fence namespace.Fence, e []audit.Entry) (Revision, error)
```

`RequestStore` implements `selfservice.Store` (`internal/selfservice/ports.go`) with the errors that the port documents. It also returns:

- `namespace.ErrFenced` for a stale fence, and for a request or a unit in another namespace than the fence.
- `audit.ErrInvalidEntry` for a `Submit`, a `Change` or an `Extend` with no audit entry, with an entry that fails `Entry.Validate`, or with an entry of another namespace than the fence.
- `selfservice.ErrInvalid` for a `Provision` with an empty field, for another unit than the one of the create, next to a `Unit`, or in a terminal change. With no collection, the error is also `collection.ErrNoCollection`.
- `collection.ErrCollectionChanged` for a `Provision` whose collection ID is not the ID of the collection with that name, and `collection.ErrNotFound` for a collection that does not exist.
- `workspace.ErrLocked` for a `Provision` of a workspace in a namespace with a manual lock, and `collection.ErrGateConflict` for gates of the collection that cannot hold for the unit.
- `selfservice.ErrUnitDeleted` for a `Provision` of a create whose unit was deleted after the server made it. The next create makes another unit.
- `selfservice.ErrUnitName` for a `Provision` whose unit name the tool refuses or that is in use.
- `selfservice.ErrInvalid` for a decision to deny, a blueprint version that does not exist, a home or a unit name that differs from the stored request, a unit that the inventory does not have, and a unit that replaces a unit that exists.
- `selfservice.ErrInvalid` for a reservation of a revision that is not a create, and for a create whose reservation does not have exactly the keys of `Request.QuotaKeys`.
- `selfservice.ErrInvalid` for a submit with no new reservation whose quota keys differ from the keys of the stored request. This includes an update and a create that takes over a reservation. A stored request with no keys takes the keys of the submit.
- `selfservice.ErrInvalid` for an `Extend` of a revision that is not `ExtendDue` at the time of the database.
- `durable.ErrFinished` for a write whose durable operation already ended (see "Restore").
- `selfservice.ErrLimit` for a submit above `MaxRequests` or `MaxInFlight` of a namespace (`internal/selfservice/selfservice.go:103`), and for a text or a JSON value above its limit.
- `selfservice.ErrInvalid` for a `ListFilter` with a limit outside 0 to 1000 or an unknown state. The limit 0 gives 100 requests. `ListFilter.Checked` has this rule for each store.
- `quota.ErrConflict` for a new reservation that a revision holds, that ended, or that ends at another time.
- `selfservice.ErrTransition` for a `Change` to `superseded`. Only a submit from git supersedes a revision.
- `selfservicestore.ErrCorruptRequest` for a stored row that fails its checks.

A create that a revision with another operation supersedes starts its `self-service.quota` operation. The unit and the reservation of a create that a create supersedes go to the new revision.

Both tables are in the backup, after `self_service_blueprint_versions`. The check of a staged backup also refuses:

- a request whose last revision does not exist, or whose applied revision does not exist or is not `applied`.
- a request with a unit whose `unit_revision` names a revision that does not exist.
- a revision whose reservation, blueprint version or request does not exist.

### Restore

This part records a decision: **lead decision, 2026-12-23**. It follows ADR 198 decision 5 and ADR 100 decision 13. The lead of the project decided it, not the owner.

A restore brings back the requests, the revisions, the reservations and the jobs of the backup. It keeps the durable operations (ADR 72 decision 5). So a revision that was in flight in the backup can have ended after the backup, and its operations can have ended too.

- **The end.** The transaction that puts the restored data live ends each revision in flight as `failed`, with the reason `restored`. No reader sees a restored revision in flight. A failure of this step fails the restore, and the live data stays as before.
- **What a person reads.** The result is unknown. The revision has one failure with the code `restored` and this message: "The result is unknown. The apply may have changed the infrastructure after the backup. A person must compare the infrastructure with the state before a new submit." The audit entry has the action `restore:end-self-service-revision`, the server as its subject, the request, the revision, the old state, the restore ID and the same message. No text says that nothing happened.
- **The restore starts no operation of `self-service.start`.** The next revision starts only when a person submits it. A job that was queued in the backup comes back as queued, and `job.reconcile` can still dispatch it (ADR 100 decision 14). So can the last approval of the job, through `Reconciler.DispatchQueued`. So a restored queued job could still run until task 2.3 is done. No route makes a request before task 2.6, so no installation has such a job now.
- **A new start key.** Each revision has a random key ID (`key_id`), which the store makes at the submit. The start key of a revision is `<request ID>/<number>/<key ID>`. The next submit after a restore can get a number that an earlier revision had, and it gets another key ID. A counter such as the fence version is not enough: two restores of the same backup can give the same value.
- **The quota.** The end of a restored create uses the path of each other failed create: an operation of `self-service.quota`. Its start key is `<start key>/quota/<random ID>`, because the operation with the key `<start key>/quota` can exist and be ended. The request keeps its unit and its quota keys, and the reservation stays open and counts. The handler of task 2.3 then settles the reservation when the unit has state, and releases it when it has none (ADR 115 decision 6).

Reason: the server cannot see what an apply did after the backup. ADR 198 decision 5 gives the reason `restored` and the rule that no apply starts again because of a restore. Its mechanism is different: it fails a unit plan or an apply only when its job does not exist, and the schedule `changeorder.reconcile` does it after the restore. Here the swap of the restore ends each revision in flight, also one whose job came back.

The store still refuses an operation that ended for the start of a write, with `durable.ErrFinished`. This is a layer that does not rely on the random keys.

A submit leaves 76 KiB of the limit of the record free. So the failures of each end fit, also the failure of the restore, and so do the facts of an apply. One large record cannot keep its revision in flight or fail the restore of the installation.

A limit that stays: a revision that ended before the backup, with a quota operation that ran only after it, ends its reservation at the end time of the reservation.

ADR 115 decision 6 and ADR 116 write the start keys with no random part. This decision adds the random part and changes no other rule of them.

### State write

This part records a decision: **lead decision, 2026-12-23**. It follows ADR 116 decisions 9 and 12, and the narrow view of `jobstore.CloseTx`. The lead of the project decided it, not the owner.

The store of a tool gives its open transaction to `selfservicestore.StateMarker`. The marker has one operation:

```go
func (m StateMarker) MarkApplied(ctx context.Context, w *selfservice.StateWrite) (bool, error)
```

- **What it applies.** The last revision of the request that owns the unit, when it is in flight and its job is the job claim of the credential of the write. Only a job token has a job claim: a write that names a job with another credential counts as a write of no job. A write of a person, of another job or of no job applies nothing. A failed apply writes a final state too, so the caller also says that the tool reported success. If not, the end of the job decides the state.
- **The entry.** One audit entry with the action `self-service:apply-revision`. It names the principal of the write (subject, kind and token ID), the job, the state version, the request and the revision. It also has each fact of "How a request was applied".
- **Facts that the server cannot record.** Lead decision, 2026-12-23: they never fail the state write. The mark applies the revision, and the record says `not-recorded` with a cause (see "How a request was applied"). The entry then has the server as its subject. It names the cause, and the state version and the job when each one is valid, but nothing of the writer. This rule changes only what the record says. It does not change which write marks a revision.
- **One transaction, and its limit.** The state write, the mark and the entry are one transaction. So a failure of the database, or of the append of the audit entry, still fails the state write, and no state commits without the mark and its entry. The rule for facts does not cover such a failure. Lead decision, 2026-12-23.
- **Why a narrow view.** A state write can do nothing else to a request. `ObserveStateVersion` opened its own transaction and took no entry. No code called it, so this change removes it from the port.
- **No commit rule.** `identity.StateOrigin.Commit` is a value that a tool reports, and not an authenticated claim. So a commit never applies a revision here. Lead decision, 2026-12-23: no state write marks a revision that has no job. An RFC settles revisions from Git before a change builds Render, and the documentation promises none before that. See the ADR check of ADR 116 in the proposal.

Round trips of `MarkApplied`. `TestStateMarkerMakesNoRoundTrip` proves each zero with a transaction that has no methods:

| State write | Added round trips |
| --- | --- |
| A unit with no request | 0 |
| A credential with no job claim, for example a person, or a credential that is no job token | 0 |
| An apply that did not succeed | 0 |

The zero for a unit with no request needs the answer `Owned`. The statement that writes the state can return it with `RETURNING EXISTS (...)` on `self_service_requests`, with no second statement. PostgreSQL 18 and SQLite 3.55 accept this form on an upsert.

This layer builds the marker and its conformance cases only. No state write calls it yet. Task 2.6 has that wiring.

**A state write of a workstation.** Confirmed lead decision, 2026-12-23: the state write marks a request directly only when the job of the revision made it. With write-back, a final state write of any origin closes the job, and the request follows its job. No second rule refuses a workstation. ADR 100 says it in two places:

- The rule of the owner, in the context of ADR 100: "With write-back, the state write from the team's CI closes the loop. OpenDustpan sees the new state version and marks the job done."
- Decision 15 of ADR 100: "A preview or a plan is not a state version. A final state write of any origin closes the job, also a state write from a workstation."

The first text names the usual writer, and the second one the rule. So a request can be "applied" by a writer that is no runner. The next part makes this visible.

### How a request was applied

This part records a requirement: **lead decision, 2026-12-23**. A request shows how it was applied, so that nobody reads "applied" as "our runner did it".

`selfservice.Applied` holds the facts: the state version, the subject, the kind of the principal, the credential, the token ID, the job, and whether the principal is the bootstrap administrator. `NewApplied` refuses facts that are not complete or that do not agree, for example a job with no job token. `RecordApplied` never fails: for such facts it makes a record with a cause. That record keeps the state version and the job when each one is valid by itself, and nothing of the writer. The facts and the cause are in `record_json`, because no query needs them. The origin is not stored: `Applied.Origin` gets it from the credential or from the cause, so the two cannot disagree. Lead decision, 2026-12-23: these are the origins.

| Origin | Credential | What the server knows |
| --- | --- | --- |
| `job` | `job-token` | A job of the server wrote the state, and the server knows its ID (`pkg/jobtoken/service.go:185`). |
| `workload` | `trust-token` | A workload proved its identity to a trust rule (`pkg/accesstoken/service.go:794`). The rule has an issuer and conditions (`pkg/trustrule/trustrule.go:210`). No field says that the workload is a CI. |
| `unknown` | `access-token`, `session` | A person or a service with this token or session (`pkg/accesstoken/service.go:796`, `internal/sessionauth/sessionauth.go:206`). |
| `not-recorded` | none | The server could not record the writer. The record has a cause, and the state version and the job when they are valid. |

**The server cannot tell the CI of a team from a workstation.** A CI can use a personal or a service token, and a person can use a service token. So the origin is `unknown` for them, and no value claims `ci` or `workstation`. The API shows the kind of the principal, the credential and the token next to it, so a person can decide. The commit that a tool reports is no claim (`pkg/identity/identity.go:179`), so the facts do not have it.

**A new kind of credential.** `TestEachCredentialHasAnOrigin` reads each kind of credential from the source of `pkg/identity`. A new kind fails the test until someone decides its origin. In a build without that decision, the kind gives `not-recorded` with the cause `credential-unknown`.

**The bootstrap administrator.** It has no kind of principal and no stored token. `principal.IsBootstrapIdentity` (`pkg/principal/breakglass_notice.go:214`) is the one definition, and it does not use the name of the subject. The caller gives its answer in `Bootstrap`, and the record shows the kind `bootstrap-administrator`. A principal with no kind that is not the bootstrap administrator gives the cause `principal-kind-unknown`.

**Causes.** Lead decision, 2026-12-23. The list is fixed, and no cause has a raw error or a text of the caller:

| Cause | Meaning |
| --- | --- |
| `facts-missing` | The write gave no fact. |
| `state-version-missing` | The write gave no state version. |
| `principal-missing` | The write gave no subject. |
| `principal-kind-unknown` | The code does not know the kind of the principal. |
| `credential-unknown` | The code does not know the credential. |
| `id-not-valid` | An ID is too long, is not UTF-8 or has a hidden character. |
| `facts-conflict` | Two facts do not agree, for example a bootstrap administrator with a stored token. |

A record with a cause keeps a job only from a job token or from `noWrite`, because no other credential proves a job. `NewUnrecorded` is the check of the reader. It refuses each record that `RecordApplied` cannot make, for example `state-version-missing` with a state version.

A failure of the database or of the audit append has no cause, because it fails the state write ("State write", "One transaction, and its limit").

- **Both paths.** `StateMarker.MarkApplied` makes the record from its state write. `Store.Change` takes it in `RevisionChange.Applied` when the request follows its job. The handler makes it with `RecordApplied`.
- **No record, no apply.** The store refuses an applied revision with neither facts nor a cause, a cause with facts that it does not keep, and a record on each other state. It checks the change, each row that it reads and each row of a staged backup.
- **The entry says the same.** `CheckAppliedEntry` refuses an entry that does not have each fact of the record. It also refuses each other `apply-` key, for example a forged `apply-job`. A submit, a new deadline and an end that is not `applied` take no such key.
- **The end of the job after its state write.** This is the usual order: the state write applies the revision, and then the handler reports the end of the job. The first `Change` of the handler gives `ErrConflict`, because the version of the request is newer. The handler reads the revision again. When it is applied, the handler sends the state `applied` with `Revision.Applied` as it read it, and an entry with its `Changes`. It does not make a new record. `Change` compares the two records. For the same one, it appends the entry and changes nothing else. For another one, it gives `ErrConflict`, so the audit log cannot contradict the revision.
- **A job that wrote no state.** A plan with no change ends its job as `succeeded` with no apply (ADR 213 decision 3). Then no state version exists. The facts name the job and say `noWrite`. The store takes this only for the job of the revision, and never for a request in Git, because only a state write closes a write-back job. In the same transaction, it also refuses `noWrite` when `unit_state.final_job` is that job, because the job did write a final state, for example one of a failed apply. The error is `ErrStateWritten`. The handler then applies the revision with the cause `facts-conflict` and the job, so the revision does not stay in flight. That column has only the last final writer. After a later writer, or for a request with no unit, this check sees nothing. So the caller must also take "no change" from the result of the job, and `pkg/job` has no field for it today (task 2.3).
- **No text keeps a revision in flight.** An identity provider can give a subject of any length and with any character. The record, the subject of the entry and its `apply-subject` all have one safe form of at most 1 KiB. An ordinary subject stays byte for byte the same, so a search finds it. A subject with a hidden character, with bytes that are not UTF-8 or with a quote at its start becomes a quoted ASCII text with escapes. A long one becomes its quoted start and the SHA-256 of all of it. Only a changed subject starts with a quote, so a reader sees the change, and two subjects do not get the same form. A row with a subject that is not in its safe form is corrupt: a subject with a quote at its start must unquote and give the same form again. For a long one, the store checks the start and the form of the hash, because it does not keep the whole subject. The other texts are IDs that the server made: at most 256 bytes, or 128 bytes for a job ID.
- **Restore.** An applied revision comes back with its facts. A revision that the restore ends gets none.

Open for task 2.6: the final state version of a unit does not keep its principal today. `unit_state` and `job.StateVersion` (`pkg/job/job.go:769`) have only the version, the commit, the job and the time. So the wiring must store the principal before a request can follow a write-back job.

## Structure

The service is an unexported type `requests` that only `NewRequests` builds. The constructor refuses a nil store, blueprint store, quota counter, job service, provisioner, authorizer or clock. Only the constructor makes a valid service.

## Risks

- A schema change between blueprint versions. Each revision pins its blueprint version.
- Count drift between the counter and the inventory. The reconcile schedule of ADR 115 decision 9 sets the settled count from the inventory.
- A reservation with no expire schedule. It still stops counting at its end time, because `quota.Counter.Usage` counts only open reservations whose end time is after the time of the check.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler | Body limit, strict decode, and the actions `self-service:request` and `self-service:read` on the namespace | A document above 64 KiB gives 413. A token without the action gets 403 and an audit entry. |
| service | `CheckAnswers` against the pinned version, and an authorization check of the action before any store write | An unknown input sent directly to the service gives a `CheckError` and no store write. |
| port adapter | The store refuses a revision with no deadline, a unit that another request owns and a start key whose operation ended, and checks the fence in its transaction | A submit with a stale fence or a foreign unit name writes nothing. |
| service, publish | The form of `collectionID`, the collection in the namespace of the blueprint, and `collection:read` of the author | A publish with SQL text as the ID, with an ID of another namespace and with a collection that the author cannot read stores no version. The last two have one answer. |
| port adapter, new unit | `MakeUnit` checks each field, the namespace of the request, of the collection and of the entry, the name by the rules of the tool, and the stable ID of the collection. | A provision with a path as its name, with a foreign collection, request or entry, with no collection or with the ID of a deleted collection makes no unit and appends no entry. |
| port adapter, restore | The swap ends each revision in flight, with new random start keys. The store also refuses an operation that ended. | A restore with a revision in each state in flight, whose operations all ended after the backup, starts no operation of `self-service.start`, and each request takes a new submit. |
| port adapter, state write | The marker checks the job claim, the namespace, the unit ID, the state of the revision and the audit entry | A write of a person, of another job, of no job, or with a job and no job token applies nothing, also when its facts cannot be recorded. A subject with a NUL, a line break or a direction override does not fail the write. A failed append leaves no state. |
| port adapter, apply | `NewApplied` refuses facts that are missing or that do not agree. The change, the read and the check of a staged backup each refuse an applied revision with no record. A second report must repeat the record. `noWrite` needs a unit whose last final state is not from that job. | An applied change with no record, with a job of another revision, or with a silent or forged audit entry writes nothing. A second report with other facts appends no entry. A row with changed facts, with a raw subject or with a cause and a fact of the writer is corrupt. |
| port adapter, read | The store decodes each row strictly and applies the rules of the document, the decision and the names again. The check of a staged backup calls the same functions. | A changed row gives `selfservicestore.ErrCorruptRequest`, and a restore of it gives `backup.ErrCorrupt`. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
Developer->>API: POST request
API->>Service: submit
Service->>Store: submit with quota write
Store->>Quota: reserve and record
Durable->>Store: make unit and record it
Durable->>JobService: start job
Runner->>Unit: apply
Durable->>Quota: settle or release
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| validation correctness | 100 | percent of bad inputs refused with the named input | request submit |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph Outside
C[Client]
end
subgraph Server
A[API]
S[Request service]
D[Store]
Q[Quota]
end
subgraph Runners
R[Runner]
end
C --> A
A --> S
S --> D
D --> Q
S --> R
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| API ingress | T | Hostile inputs in a request | boundary check | Strict decode and `CheckAnswers` | An extra input gives 422 and no unit |
| API ingress | D | Large request body | limit | `MaxDocumentBytes` body limit | A body above the limit gives 413 |
| API ingress | E | Request without the grant | authorize at point of use | Action check at each route and in the service | The server denies a token without the action and writes an audit entry |
| API ingress | I | Blueprint of another namespace | fail closed | Unknown blueprint gives 404 | A blueprint of another namespace gives 404 |
| Runner | T | Hostile answers in the render | encode or contain | The render adapters write answers as data | Shell and template markers stay data |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Provision then start job | Unit made but job start fails | The durable operation retries with the same start key | One unit and one job. The reservation stays until settle, release or its end time. |
| Make unit | The server stops after the write of the unit and before the commit | The durable operation runs again | No unit after the stop. One unit after the second run, and the request names it. |
| Submit | Quota exceeded | The client changes the answers or waits | No request, no revision, no unit and no reservation |

## Change impact (checked on main)

- `pkg/dustpan/selfservice.go` and `pkg/dustpan/builtin_stores.go` wire the new store and routes.
- `internal/store/sqlite/migrations/0168_baseline.sql` and `internal/store/postgres/migrations/0168_baseline.sql` get the new tables. No tag shipped, so no new migration file.
- `internal/servertest/servertest.go:855` adds the request store next to the blueprint store.
- `docs/reference/self-service-api.md` lists the new routes.

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407 decision 5): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the sentinel `runner.ErrPoolRequired`, which is on main. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the code `runner.pool-required`, which is on main in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`self-service`). This change reuses the sentinel and the code.
- **Why this code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request, before any write. If the last pool goes away after the check, the existing failure path of the job start applies. When no pool exists, that failure path writes an audit entry with the code `runner.pool-required` and leaves no queued job.
