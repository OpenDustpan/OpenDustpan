---
version: 7
---

Roadmap: `docs/roadmap.md:361` (Blueprints).

## Why

**Persona: developer.** As a Developer, I try to create a stack or workspace from a blueprint without special knowledge. Today no route takes my request.

The user path this change must make work:

1. **Docs page.** Read the guide, and find a published blueprint version of the namespace
2. **API.** Submit a Self-service request with answers through the tool-neutral API
3. **API.** Read the failure that names the input or the quota, and fix the document
4. **API.** Read the request and its revision, and watch the runner job apply the new stack or workspace

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Request names an input that the blueprint does not allow | 422 self-service.check-failed: each failure names its input and its code, for example `unknown-input`. Read the blueprint version and its inputs. | `GET /api/dustpan/v1/self-service/blueprints/{namespace}/{blueprint}/versions/{version}` |
| Quota refuses a create past its limit | 422 self-service.check-failed: the failure has the code `quota` and names the rule and its limit. List the units of the namespace. | `GET /api/dustpan/v1/namespaces/{namespace}/units` |
| Request names a blueprint of another namespace or a missing name | 404 self-service.blueprint-not-found: the blueprint is unknown in this namespace. List the blueprints of the namespace. | `GET /api/dustpan/v1/self-service/blueprints/{namespace}` |
| Another revision of the request has not ended | 409 self-service.request-in-flight: the request has a revision in flight. Read the request and wait for its revision to end. | `GET /api/dustpan/v1/namespaces/{namespace}/self-service/requests/{request}` |
| A Self-service request fails with 409 `runner.pool-required`. | The namespace has no runner pool for jobs, so the server cannot apply the unit. Make a pool, then submit the request again. | `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools` |

Evidence for the claims above:

- The publish guide exists, and it has no request step. Proof: `docs/guides/publish-a-blueprint.md`.
- The e2e path test skips each step after the publish step. Proof: `e2e/path_self_service_test.go:9` says "The other five steps wait for routes and pages that main does not have."
- The e2e path test expects 422 for a bad input. Proof: `e2e/path_self_service_test.go:4` says "gets a 422 for a size that is too large".
- The blueprint routes are the only Self-service routes on main. Proof: `internal/api/selfservice/selfservice.go:31-35` (`BlueprintsPath` to `RetirePath`).

## What Changes

- NEW SQL tables for requests and revisions in each dialect, and a SQL adapter of `selfservice.Store` for SQLite and for PostgreSQL that runs the suite `selfservicetest.Run`
- NEW end of each revision in flight in a restore, and a narrow view that lets the state write of a job apply its revision
- NEW adapters of `selfservice.UnitTx` for each tool, in the SQL stores: a change of a create in flight makes its unit and records it in one transaction
- NEW adapter of `selfservice.UnitRemover` for each tool, in the internal wiring. The port replaces `UnitProvisioner`, whose method `Provision` the change of the store replaces
- NEW request service in `internal/selfservicesvc/requests.go`: the methods Submit and Get of `selfservice.Service`, and a list
- NEW method `GetByID` of `selfservice.Store`: a request by its ID in its namespace
- NEW failure code `rule-unsupported` for a blueprint rule that the server cannot check, `unit-name` for a unit name that is not valid or in use, `tool` for a version of another tool than the one of the unit, and `collection` for a create from a blueprint that names no collection or, for a requester who can read each collection of the namespace, one that is gone
- NEW field `collectionID` of the blueprint document: the stable ID of the collection that gets each new unit. A publish checks it, and refuses with the NEW error code `self-service.blueprint-collection-not-found`. The description of a version shows the collection, and warns when there is none
- The quota counter counts two rules with one key one time each
- NEW durable handlers for the operations `self-service.start` and `self-service.quota`
- NEW route POST /api/dustpan/v1/namespaces/{namespace}/self-service/requests for a submit with Idempotency-Key
- NEW route GET /api/dustpan/v1/namespaces/{namespace}/self-service/requests for a list
- NEW route GET /api/dustpan/v1/namespaces/{namespace}/self-service/requests/{request} for a read
- NEW error codes for the request routes in `internal/errcode/catalog_selfservice.go`
- Wire the request store, the service and the routes in `pkg/dustpan`
- NEW guide that requests a unit, run by an e2e test

Out of scope:

- The methods Check, Options, Render and Cancel of `selfservice.Service`, and the port `selfservice.Rechecker`
- The expire schedule `self-service.expire` and its Extend of the deadline
- Ephemeral units with time to live and destroy approvals
- Environment promotion and comparison of configs
- Artifact registry, curated upstreams and upgrade pull requests
- Job proxy rules and credential handling
- Console catalog and create form
- Gates for blueprint rules, owned by turn-blueprint-rules-catalog-into
- A choice of the collection by the requester, and an option of the blueprint that stops a later move of the unit

Depends on work that is not on main. Until both parts are, no runner applies a request, so the routes stay closed to users (tasks 2.5, 2.6 and 4.2):

- The start of an apply on a runner. Today `startsOnRunner` in `pkg/dustpan/jobservice.go` accepts a plan job only. The change `approval-defaults-take-effect-live` lifts this for OpenTofu. The Pulumi CLI needs its own part, because `checkRunnerTool` accepts OpenTofu only: issue #5570, step 2, after the plan job of the change `run-pulumi-plan-jobs` and after #5634. It has no OpenSpec change yet.
- A rendered file set as the source of a job. Today `job.Location` cannot name one, and no code stores one. This change builds it (task 2.7), after the store of uploaded file sets and its job reference are on main.

Depends on (both are on main):

- add-sql-adapter-quota-counter. Proof: `internal/store/sqlite/quota.go:36` and `internal/store/postgres/quota.go:37` implement `quota.Counter`.
- wire-self-service-blueprints-binary. Proof: `pkg/dustpan/builtin_stores.go:489` and `:509` call `WithSelfServiceBlueprints`.

## Usability

Where the path still costs the person time or surprises them:

- A failure of the checks names the input or the quota rule, and the one read that helps.
- The read of a request shows the state of its last revision and the job ID.

## What main already does

Each fact names its file, line and symbol on main. The change specifies only the difference. The line numbers of `internal/selfservice` are those after task 2.1, which changed these files. It does not add the package `pkg/catalog` or `pkg/quota`. The domain lives in `internal/selfservice` and `internal/quota`.

- The request, the revision and the submission: `Request`, `Revision`, `Revision.Key`, `Submission` and `QuotaWrite` in `internal/selfservice/request.go`.
- The job start of a revision: `StartRequestFor` in `internal/selfservice/request.go`. The idempotency key of the job is the revision key.
- The start key of the quota operation: `QuotaKey` in `internal/selfservice/request.go`. The durable kinds in the same file: `KindStart`, `KindQuota` and `KindExpire`.
- The store port: `Store` in `internal/selfservice/ports.go`. `Submit` makes the unit and reserves and records quota in the store transaction. The port also has Get, Revision, ListRequests, Change and Extend. Task 2.1 removed ObserveStateVersion, which no code called.
- The service port: `Service` in `internal/selfservice/ports.go`. No type on main implements it.
- The unit ports: `UnitTx` and `UnitRemover` in `internal/selfservice/ports.go`. No adapter on main implements them. This change adds the adapters of `UnitTx`.
- The input check: `internal/selfservice/check.go:96` (`CheckAnswers`) gives one `Failure` for each bad input. `:64` (`CheckError`) matches `ErrCheckFailed`.
- The request document and its limit: `internal/selfservice/document.go:90` (`ParseDocument`) and `:21` (`MaxDocumentBytes`, 64 KiB).
- The render adapters for each tool: `internal/selfservice/render/pulumi.go` and `internal/selfservice/render/tofu.go`.
- The quota port: `internal/quota/counter.go:86` (`Tx`), `:120` (`Counter`), `:37` (`Reservation`). `internal/quota/quota.go:245` (`ExceededError`).
- The conformance suites: `internal/selfservice/selfservicetest/selfservicetest.go:69` (`Run`, with `requests.go` and `submits.go`) and `internal/selfservice/selfservicetest/units.go:32` (`RunUnitTx`). The memory store of `mem_test.go` runs `Run`. The SQL stores of task 2.1 run it too.
- The actions: `internal/selfservice/actions.go:31` (`self-service:request`) and `:44` (`self-service:read`).
- The blueprint service and routes: `internal/selfservicesvc/blueprints.go:62` (`New`) and `internal/api/selfservice/selfservice.go:31-35`.
- The Idempotency-Key parser: `pkg/idempotency/idempotency.go:73` (`ParseKey`).
- The code for a missing blueprint: `internal/errcode/catalog_selfservice.go:8` (`self-service.blueprint-not-found`).

What main did not have before task 2.1 of this change. Proof at 6726d8f: `rg -ln "selfservice\.(Store|Submission|UnitTx|UnitProvisioner)\b" --glob '!internal/selfservice/**' .` returns no Go file. `rg -n "CREATE TABLE \S*self_service" internal/store/*/migrations` returns only the two blueprint tables of each dialect.

## ADR check

Each quote comes from the file in `docs/adr/`. The owner tag follows the rule of `openspec/project.md`. The "Changed by" chain and the "Current rule" come from `docs/adr/INDEX.md`.

**ADR 110: The Catalog: a gateway of declarative requests on the job model** (not owner-tagged by the rule of `openspec/project.md`. Its context records decisions of the owner of 17 October 2026).

- Decisions that apply: 1 (current, with ADR 272), 2 (current), 4 (current), 6 (current), 7 (current), 8 (current).
- Changed by: ADR 210 changes. ADR 218 extends. ADR 222 supersedes decision 9. ADR 225 changes decision 9. ADR 286 changes. ADR 305 extends. ADR 308 extends. ADR 407 changes decision 5, only for requests of the origin `rollout`.
- Current rule: this ADR, with ADR 210, 218, 222, 225, 286, 305, 308, 407.
- Quote: "One request, one unit. A Catalog request asks for one unit from one blueprint, in the namespace of the request."
- Quote: "A request has revisions. Each submit of a document makes a new revision of the request, with a number that grows by 1."
- Quote: "The Catalog makes the unit before its first job. A job needs a unit with a stable unit ID (ADR 100 decision 2)."
- Quote: "The Catalog starts jobs through `job.Service` only. A revision gives one `job.StartRequest`."
- Quote (decision 6): "The make is idempotent by the request ID."
- Quote (decision 6): "a second call for one request returns the same unit"
- Effect: The change follows one request one unit, revisions, the unit before the job, and jobs through `job.Service`. The store keeps the unit of a request, so a second change of the same create keeps it. Decision 6 gives this rule to the suite of `UnitTx`. Here the suite of the store has it, with the same result for a caller: one revision never gets two units (design.md, decision 18). The package is `internal/selfservice`, by ADR 286 and ADR 272.
- Conflict: none.

**ADR 51: Collections: a named set of units in a namespace** (not owner-tagged by the rule of `openspec/project.md`).

- Decisions that apply: 4 (current), 5 (current, extended by ADR 61), 9 (current).
- Changed by: ADR 61 extends decision 5. ADR 248 changes decision 2. ADR 311 extends. ADR 346 extends decision 6. ADR 408 extends decision 7.
- Current rule: this ADR, with ADR 61, 248, 311, 346, 408.
- Quote (decision 4): "Each unit is in exactly one collection."
- Quote (decision 9): "A blueprint (RFC 14) can name the collection of the unit that it makes."
- Effect: The blueprint has the field `collectionID`. It can be empty, and then a create is refused.
- Conflict: none. The option that stops a later change of the collection is not built.

**ADR 61: A unit from the CLI gets its collection from placement rules or the TFE project** (not owner-tagged by the rule of `openspec/project.md`. Its context records a choice of the owner).

- Decisions that apply: 4 (current), 5 (current).
- Changed by: ADR 329 extends decisions 1 and 3.
- Current rule: this ADR, with ADR 329.
- Quote (decision 4): "After the server finds the collection, it checks that the caller has a grant that allows it to make a unit in that collection, on the collection or on an object that holds it (ADR 52)."
- Quote (decision 4): "When the check fails, the error names the collection and the rule or the project that chose it."
- Quote (decision 5): "The API and blueprints name the collection directly."
- Quote (decision 5): "Rules and TFE projects apply only to units that a CLI makes."
- Effect: The collection of a request comes from its blueprint, never from a placement rule. The requester needs `collection:create-unit` on it, next to `self-service:request` on the blueprint. The text of decision 4 is about a unit that a CLI makes. Decision 5 and ADR 51 lead a blueprint to the same check.
- Difference on purpose, with the error of decision 4: the refusal names the collection only to a requester who can read it. A requester of a blueprint often has no grant on the collection, and with the name the answer would tell that the collection exists. For the same reason, a requester who cannot read the collection gets the same answer when the collection is gone. The audit entry always has the ID, and the name when the server found the collection. The person who runs a CLI gave the project or the stack name, so the name of the collection tells them less.
- Conflict: none.

**ADR 362: Owner decisions of 8 November 2026** (owner-tagged, decision 1).

- Decisions that apply: 1 (current).
- Quote (decision 1): "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it."
- Effect: The blueprint keeps the stable ID of the collection. The name is only in the answers.
- Conflict: none.

**ADR 115: Quotas and reservations** (not owner-tagged by the rule of `openspec/project.md`. Its context records decisions of the owner of 17 October 2026).

- Decisions that apply: 1 (current, with ADR 272), 4 (current), 5 (current), 6 (current), 8 (current), 9 (current).
- Changed by: ADR 222 changes decision 2. ADR 222 supersedes decision 13. ADR 224 changes decision 2. ADR 224 supersedes decision 13. ADR 226 supersedes decision 13. ADR 241 extends. ADR 286 changes.
- Current rule: this ADR, with ADR 222, 224, 226, 241, 286.
- Quote: "The settled count of a key counts the units whose request holds the key."
- Quote: "A reservation holds a unit for a create in flight."
- Quote: "A reservation ends in one of two ways."
- Quote: "An update or a destroy reserves nothing."
- Quote (decision 6): "The Catalog calls them in a durable operation of the kind `catalog.quota` with the start key `<request ID>/<revision>/quota`"
- Quote: "The settled count follows the inventory."
- Effect: The submit reserves in the store transaction through `quota.Tx`. The store refuses a create whose request does not have the keys of its reservation, and a reservation of another operation. The operation `self-service.quota` settles or releases at the end of the revision. A create that failed and whose unit has state settles, also after a restore.
- Quote (decision 5): "`Reserve` is idempotent by the reservation ID, which is the revision: `<request ID>/<revision>`."
- Conflict: two. The first is with the reservation ID of decision 5. The service makes the reservation before the store gives a new request its ID, so the ID is random, and the revision keeps it. A retry makes no second reservation, because of the Idempotency-Key and the rule of one revision in flight. The second is with the start key of decision 6. The lead decision of 2026-12-23 on the restore needs a start key that no earlier operation can have, because a restore keeps the operations of the time after the backup. So the change adds a random part to `<request ID>/<revision>/quota`. The change keeps each other rule of decision 6.

**ADR 116: Request states, jobs, approvals and freezes** (not owner-tagged by the rule of `openspec/project.md`. Its context records a decision of the owner).

- Decisions that apply: 5 (current, changed by ADR 222 and ADR 225), 9 (current, changed by ADR 299), 12 (current), 13 (current).
- Changed by: ADR 222 changes decisions 5 and 6. ADR 225 changes decisions 5 and 6. ADR 286 changes. ADR 299 changes decision 9.
- Current rule: this ADR, with ADR 222, 225, 286, 299.
- Quote (decision 5): "starts a durable operation `catalog.start` with the start key `<request ID>/<revision>`, all in one transaction."
- Quote (decision 9): "The next final state version of the unit at exactly that commit, or after the render when the tool reports no commit, makes the revision `applied` (`catalog.Store.ObserveStateVersion`)."
- Quote: "When both revisions are creates, the new revision takes over the unit and the reservation of the old one."
- Quote: "The Catalog applies this rule in the transaction of the state write"
- Quote: "the store checks the fence and appends the audit entries in the transaction of each write"
- Quote: "from `catalog.ExtendLead` before the deadline, moves the deadline of the revision and the end time of its reservation by the grace of 1 day"
- Effect: The store applies the supersede, the audit entries and the deadline rules. The narrow view `StateMarker` applies a revision in the transaction of the state write, with an audit entry.
- Conflict: one, with the start key of decision 5. The lead decision of 2026-12-23 on the restore needs a start key that no earlier operation can have. So the change adds a random part to `<request ID>/<revision>`. The change keeps each other rule of decision 5.
- Conflict: one more, outside the scope of this change. Decision 9 applies a revision from git, which has no job, at a state version with its commit. Task 2.1 removed `ObserveStateVersion`, the port method of that rule, which no code called. Lead decision, 2026-12-23: no state write marks a revision that has no job, an RFC settles this before a change builds Render, and the documentation page of blueprints promises no revision from Git before that. Reason: a commit is a value that a tool reports, and no authenticated claim. Render makes such revisions, and Render is out of scope.

**ADR 100: A shared job model on durable operations** (the owner approved its decisions on 17 October 2026).

- Decisions that apply: 13 (current), 14 (current, changed by ADR 439), 15 (current, changed by ADR 299).
- Changed by: no ADR changes decision 13. ADR 439 changes decision 14. ADR 299 changes decision 15: only the poll `job.review-watch` ends. The chain of the other decisions is in `docs/adr/INDEX.md`.
- Current rule: this ADR for decision 13, this ADR with ADR 439 for decision 14, and this ADR with ADR 299 for decision 15.
- Quote: "The durable operations are control tables, which a restore keeps (ADR 72 decision 5)."
- Quote: "A phase that changes resources never dispatches again because of a restore."
- Quote (decision 14): "It dispatches queued jobs whose wait ended"
- Quote (context, a rule of the owner): "With write-back, the state write from the team's CI closes the loop. OpenDustpan sees the new state version and marks the job done."
- Quote (decision 15): "A final state write of any origin closes the job, also a state write from a workstation."
- Effect: A restore ends each revision in flight and starts no operation of `self-service.start`. This does not stop a queued job that the restore brings back: `job.reconcile` of decision 14 can still dispatch it, and so can the last approval of the job. Task 2.3 must stop that job before the feature is reachable. The store never takes an operation that ended for the start of a write.
- Conflict: none. Decision 15 closes a write-back job at a final state version of any origin. The request then follows its job, so a state write of a person can still end a write-back job, and through it the revision. The lead confirmed this reading on 2026-12-23: no second rule refuses a workstation, and the request shows who wrote the state (design.md, "How a request was applied").

**ADR 198: Change order history, blame, retention and backups** (not owner-tagged).

- Decisions that apply: 5 (current). It is the rule for change orders. The lead applied its reason `restored` and its rule of no second start to requests on 2026-12-23. The mechanism differs (design.md, "Restore").
- Changed by: -.
- Current rule: this ADR.
- Quote: "An apply never starts again because of a restore"
- Effect: A restored revision in flight ends as failed with the reason `restored`, and says that its result is unknown.
- Conflict: none.

**ADR 117: Catalog actions, audit entries, routes and limits** (not owner-tagged).

- Decisions that apply: 4 (current), 5 (current, paths changed by ADR 210), 6 (current).
- Quote (decision 4): "A list shows what the caller can read."
- Quote (decision 6): "They hold no answer value"
- Changed by: ADR 210 changes. ADR 213 changes decision 2. ADR 213 extends. ADR 222 changes decisions 2, 5, 6 and 7. ADR 230 changes decisions 2, 5, 6 and 7. ADR 286 changes.
- Current rule: this ADR, with ADR 210, 213, 222, 230, 286.
- Quote: "the header `Idempotency-Key` makes a retry safe."
- Quote: "`409` for `catalog.ErrInFlight`, `422` with every failure of the checks"
- Quote: "A failure of the checks is a list of `{input, code, message}`, so a form can show each failure next to its input."
- Effect: A failure of the checks, also a quota failure, answers 422 with the list of failures. A revision in flight answers 409. A list checks the action for each request and says when it can lack requests, which includes each time that it removed one. The entry of an accepted submit names the agent, the request, the revision and the changed inputs, with no answer. A refused submit has no revision, so its entry names none (design.md, decision 15).
- Conflict: none.

**ADR 210: The tool-neutral API: one prefix, resource paths, action names, versions and a style guide** (not owner-tagged by the rule of `openspec/project.md`).

- Decisions that apply: 3 (current).
- Changed by: ADR 247 extends decision 3. ADR 286 changes.
- Current rule: this ADR, with ADR 247, 286.
- Quote: "An object of a namespace | `/api/dustpan/v1/namespaces/{namespace}/<collection>[/{id}]`"
- Effect: The request routes sit under `/api/dustpan/v1/namespaces/{namespace}/`. The read names the request by its ID.
- Conflict: none.

**ADR 213: Job tokens and outputs, plans with no change, the start policy input, bulk calls, the options action, forge connections and locks** (not owner-tagged).

- Decisions that apply: 3 (current).
- Changed by: no ADR changes decision 3.
- Current rule: this ADR.
- Quote: "When the plan phase of a job finds no change, the job ends `succeeded`. The apply phase does not run"
- Effect: A runner job can apply a revision and write no state version. The revision then shows the job and says that it wrote none.
- Conflict: none.

**ADR 218: What a namespace is for, and when to make a namespace or a collection (owner)** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current).
- Changed by: ADR 248 changes decisions 1, 2 and 5. ADR 286 changes.
- Current rule: this ADR, with ADR 248, 286.
- Quote: "A blueprint never serves another namespace (owner). A request of the catalog (ADR 110) in namespace A can use only the blueprints of A."
- Effect: A request uses only blueprints of its own namespace. Another namespace answers as a missing name.
- Conflict: none.

**ADR 228: Expr computes values** (owner-tagged, decision 1).

- Decisions that apply: 1 (current).
- Changed by: ADR 286 changes.
- Current rule: this ADR, with ADR 286.
- Quote: "Expr never decides whether a change may go on. Each rule that decided in Expr is a gate (ADR 224 decision 5)."
- Effect: The request service runs no rule in Expr. It refuses a submit to a blueprint version with such a rule. Expr computes `unitName` only.
- Conflict: none.

**ADR 272: The public SDK surface** (decisions 1 to 3 are owner decisions).

- Decisions that apply: 4 (current).
- Changed by: ADR 364 extends decision 4. ADR 430 changes decision 4.
- Current rule: this ADR, with ADR 364, 430.
- Quote: "A package is SDK only when it is `pkg/dustpan`, when it declares a type that the port closure reaches, or when it is the conformance suite of a port that the closure reaches. Any other package moves to `internal/`."
- Effect: The change uses `internal/selfservice` and `internal/quota` and adds no package under `pkg/`.
- Conflict: none.

**ADR 286: Self-service, failover and promotion: three renames** (not owner-tagged).

- Decisions that apply: 6 (current).
- Changed by: -.
- Current rule: this ADR.
- Quote: "Other uses of "catalog" stay (PM decision under the owner's delegation)."
- Effect: Copy and paths say Self-service. The error code file keeps its name `catalog_selfservice.go`.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- What ends a request that a restore brings back in flight, and how does its next revision start? Lead decision, 2026-12-23: the restore ends the revision as failed, with the reason `restored` and an audit entry, and says that the result is unknown. The restore starts no operation, but a restored queued job could still run until task 2.3 is done. The next submit gets a start key with a new random part. It follows ADR 198 decision 5 and ADR 100 decision 13 (design.md, "Restore").
- How does a state write apply a revision, and which audit entry does the revision get? Lead decision, 2026-12-23: a narrow view of the transaction of the state write applies the revision of its own job, and appends one entry. It follows ADR 116 decisions 9 and 12 (design.md, "State write").
- Who applied a request, when a workstation can close a write-back job? Lead decision, 2026-12-23: the request and its audit entry show the state version, the writer and the origin. The server cannot tell a CI from a workstation, so the origin is `job`, `workload` or `unknown` (design.md, "How a request was applied"). The bootstrap administrator has a kind of its own.
- What happens to a state write when the server cannot record how it applied the revision? Lead decision, 2026-12-23: the revision is applied and the state write passes. The record says `not-recorded` with a cause from a fixed list. A failure of the database or of the audit append still fails the state write, because the write, the mark and the entry are one transaction (design.md, "State write").
- Which rule applies to a revision from Git that has no job? Lead decision, 2026-12-23: no state write marks it. An RFC settles it before a change builds Render, and the documentation promises no revision from Git before that.
- What does the server do with a blueprint rule in Expr? ADR 228 decision 1 (owner): Expr never decides. The submit fails closed with `rule-unsupported` until the rules are gates (design.md, decision 8).
- Does one request make one or many units? ADR 110 decision 2: one unit. Decisions 6 and 7: the unit first, then one job.
- Where does the code live? On main, in `internal/selfservice`, `internal/selfservicesvc` and `internal/quota`. ADR 272 decision 4 moves a package that the port closure does not reach to `internal/`.
- How do quotas count units in flight? ADR 115 decisions 4 to 6 and 9: settled plus reserved, settle or release, the inventory wins.
- Which status does a failure of the checks get? ADR 117 decision 5: 422 with every failure. The e2e path test on main expects 422 too.
- Can a request use a blueprint of another namespace? ADR 218 decision 3: no, answered as not found.
- How does a retry stay idempotent? The route takes Idempotency-Key (ADR 117 decision 5). The job start key is the revision key (`StartRequestFor`).
- What does the request service leave for later? Check, Options, Render, Cancel and the expire schedule. A reservation still ends at its end time, because `quota.Counter.Usage` counts only open reservations whose end time is after the time of the check (`internal/quota/counter.go:140`).
- Is the feature available in a namespace with no runner pool? No. Owner decision Q43-3 of 5 Dec 2026 (ADR 407 decision 5): a feature that needs the server to act is not available without runners, and the API says why. The refusal uses the code `runner.pool-required`, which is on main (design.md, "Runner pool required").

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Regrounded by hand against main at bdc9ea147, and the facts of "What main already does" again at 6726d8f.
