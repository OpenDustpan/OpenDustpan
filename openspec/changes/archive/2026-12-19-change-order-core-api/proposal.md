Issue: #4100.

Roadmap: the change order core of ADR 190, the third of three changes. Decisions: ADR 197 decisions 1 to 6 and 8; ADR 210 decisions 3, 5, 6, 7 and 10; ADR 190 decision 12.

## Why

**Persona: platform engineer of a team, and the developer who automates a change across many stacks and workspaces.** A change across many units needs one record that people can find, read and end. After `change-order-core` and `change-order-core-store`, a change order exists in the library only. No person can reach it. This change gives it the REST API of ADR 197 and ADR 210, the actions, the audit entries and the idle timeout that each answer shows.

The user path this change must make work:

1. **Create.** A person sends `POST /api/dustpan/v1/namespaces/{namespace}/change-orders` with a title, a description and the unit IDs of 1 to 100 stacks and workspaces, and an `Idempotency-Key`. The server answers `201` with the change order and revision 1, in the state `planning`.
2. **List.** The person sends `GET /api/dustpan/v1/namespaces/{namespace}/change-orders` with the filters `state`, `unit` and `author`, and `pageSize` and `pageToken`. The answer holds only the change orders that the person can read on each unit, and the count that it left out.
3. **Get.** The person sends `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}` and reads the change order and its current revision.
4. **Close.** An author sends `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/close` with a reason. The change order ends `closed`.
5. **Idle timeout.** Each answer shows the effective timeout in `idleTimeoutSeconds` and the time of the expiry in `expiresAt`. The schedule that expires idle change orders is not in this change: it needs its own housekeeping principal, a stored grant on each namespace and its own action (ADR 370 decision 2, ADR 394 decision 2). A later change adds it (issue #5456).
6. **Audit.** Each create and close writes one audit entry in the transaction of its write. The person reads it with the audit API.

Errors the person may hit (each one names the one action that helps):

- `400` with the NEW code `changeorder.invalid` for a bad title, an unknown unit, a unit of another namespace, a unit that the person cannot read, or more than 100 units. The message names the first bad field. The three unit cases give the same message.
- `400` with the NEW code `changeorder.reason-required` for a close with no reason.
- `404` with the NEW code `changeorder.not-found` for an unknown ID, and for a change order with a unit that the person cannot read with the NEW action `changeorder:read`.
- `403` with `access.denied` for a missing NEW action `changeorder:author` on a unit. The message names the action.
- `403` with the NEW code `changeorder.not-author` for a close by a person who is not an author, and the NEW code `changeorder.agent-denied` for a create or a close by an agent.
- `409` with the NEW codes `changeorder.conflict`, `changeorder.transition`, `changeorder.finished` and `changeorder.applying`.
- `422` with the NEW code `changeorder.limit` above 1,000 open change orders in the namespace or 16 for one unit.

Evidence for the claims above:

- No change order route exists on main. Proof: `rg -n 'change-orders' internal/api pkg/dustpan` gives no line.
- No change order action exists on main. Proof: `rg -n 'changeorder:' pkg/identity` gives no line.

## What Changes

- The NEW actions `identity.ActionChangeOrderRead` (`changeorder:read`) and `identity.ActionChangeOrderAuthor` (`changeorder:author`) in `pkg/identity/identity.go`, with the family `data` in `pkg/access/access.go`.
- The built-in roles in `pkg/access/roles.go`: each built-in role with `unit:read` gets the NEW `changeorder:read`, and each built-in role with `unit:run-plan` gets the NEW `changeorder:author` (ADR 197 decision 3).
- NEW package `internal/changeordersvc` with the NEW `changeordersvc.Service`: create, get, list and close. It checks the actions on each unit, calls the NEW `changeorder.CheckAgent` of `change-order-core`, builds the audit entries and calls the NEW `changeorder.Store` of `change-order-core-store`.
- NEW package `internal/api/changeorders` with the NEW `changeorders.Handler` and four NEW routes: `POST /api/dustpan/v1/namespaces/{namespace}/change-orders`, `GET /api/dustpan/v1/namespaces/{namespace}/change-orders`, `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}` and `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/close`. The create and the close take `Idempotency-Key`.
- NEW error codes in the NEW file `internal/errcode/catalog_changeorder.go`, listed in `internal/errcode/catalog.go`, with their lines in the NEW file `internal/errcode/testdata/catalog/changeorder.txt`.
- Wiring in the NEW file `pkg/dustpan/changeorders.go` and in `pkg/dustpan/dustpan.go`, and the route type in `pkg/dustpan/route_declarations_internal_test.go`.
- The API description `internal/api/apidesc/openapi.json`, written again by its generator.
- The e2e step in the NEW file `e2e/change_orders_test.go`, the docs commands test in the NEW file `e2e/change_orders_docs_test.go`, and the route coverage in the NEW file `e2e/coverage_changeorders.go` and `e2e/coverage.go`.
- The NEW guide `docs/guides/change-orders.md`, the NEW reference `docs/reference/change-orders-api.md`, a new section in `docs/reference/tool-neutral-error-codes.md`, and the guide in `docs/commands-checked-pages.txt`.

Out of scope:

- The actions `changeorder:comment`, `changeorder:approve` and `changeorder:apply`, and their roles. Each one comes with the change that serves its first route: the NEW changes `change-order-reviews` and `change-order-apply`.
- The routes of revisions, the review view, the cause diff, drafts, reviews, threads, the apply and redaction (ADR 197 decision 5). They come with the changes of ADRs 191 to 194 and 198.
- The operation and the code location of each unit, and the start of the plan jobs (ADR 191 decision 2). They come in the NEW change `change-order-plans`. Until then, the create entry lists the units with no operation, and the change order stays `planning`.
- The requirements in the answer of a get, and the filter `reviewer` of a list. They come with the reviews.
- The notifications of ADR 197 decision 7. They come in the NEW change `change-order-notifications`.
- The policy check of each write, and the 429 limit of reviews. They come with the policy and the reviews.
- The schedule `changeorder.reconcile` that expires idle change orders. It needs its own housekeeping principal, a stored grant on each namespace and its own action (ADR 370 decision 2, ADR 394 decision 2). A later change adds it (issue #5456). The store method `ExpireChangeOrder` and `Order.Expire` of `change-order-core-store` stay, with their tests.
- The part of `changeorder.reconcile` that applies the observation of jobs (ADR 190 decision 12). It comes in `change-order-plans`.

Depends on: `change-order-core-store`.

## Usability

Where the path still costs the person time or surprises them:

- A change order stays `planning` until `change-order-plans` lands, and no plan job starts. The guide says so in its first section.
- A person who can read some units of a change order but not all gets `404`, as for an unknown ID. The guide says that the person needs the NEW `changeorder:read` on each unit, and gives the command that lists the grants of the person.
- A close needs a reason. The guide says that the reason stays in the audit log, and that a person must not put a secret in it.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The catalog of actions. (`pkg/identity/identity.go:717 (Actions)`)
- The family of each action. (`pkg/access/access.go:121 (families)`)
- The built-in roles. (`pkg/access/roles.go:450 (BuiltInRoles)`)
- The actions of each built-in role. (`pkg/access/roles.go:306 (builtInActions)`)
- The scope check of one object in a list. (`pkg/identity/identity.go:1371 (Scope.Contains)`)
- A tool-neutral handler with a route table of reads and actions. (`internal/api/drift/routes.go:72 (Handler.buildRoutes)`)
- One 404 for an unknown object and for an object that the caller cannot read. (`internal/api/drift/drift.go:187 (classify)`)
- A refused read writes one denial entry. (`internal/api/drift/ipallow_test.go:176 (TestRefusedReadWritesOneDenialEntry)`)
- A route that takes `Idempotency-Key`. (`internal/api/jobs/routes.go:165 (Handler.buildRoutes)`)
- The idempotency middleware. (`internal/api/idempotent/idempotent.go:131 (New)`)
- The error codes of one area. (`internal/errcode/catalog_drift.go:12 (driftSpecs)`)
- The list of areas. (`internal/errcode/catalog.go:77 (areas)`)
- The fence of each namespace. (`pkg/namespace/namespace.go:173 (Namespace.Fence)`)
- Audit changes as keys and values. (`internal/trustrulesvc/exchange.go:717 (exchangeEntry)`)
- The wiring of the drift handler. (`pkg/dustpan/drift.go:28 (newDriftHandler)`)
- The route coverage of the e2e suite. (`e2e/coverage_drift.go:16 (coverageDriftRoutes)`)
- A docs page whose commands a test runs. (`e2e/freeze_docs_test.go:24 (TestFreezeGuideCommands)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 197: Change order actions, routes and audit entries** (not owner-tagged).

- Decisions that apply: 1 (current), 2 (current), 3 (current), 4 (current), 5 (changed), 6 (changed), 8 (current).
- Changed by: ADR 210 changes the route paths and the server: action names; ADR 222 changes decisions 5 and 6; ADR 229 changes decision 6; ADR 230 changes decisions 5 and 6. Chain to the end: ADR 210, ADR 222, ADR 229, ADR 230.
- Current rule: this ADR, with ADR 210, 222, 229, 230. The changes of ADRs 222, 229 and 230 are about gates and policy, which this change does not serve.
- Quote: "The object of a change order action is each unit."
- Quote: "Each built-in role with `unit:read` gets `changeorder:read` and `changeorder:comment`."
- Quote: "Each built-in role with `unit:run-plan` gets `changeorder:author`"
- Quote: "A list returns only the change orders whose units the caller can read with `changeorder:read`, each one. It says when it left out change orders (ADR 17)."
- Quote: "`400` for `ErrInvalid` and `ErrReasonRequired`, `404` for `ErrNotFound`, `409` for `ErrConflict`, `ErrTransition`, `ErrFinished`, `ErrApplying`"
- Quote: "The object is the namespace, and the entry lists the unit references with their unit IDs."
- Quote: "A create or an attach names at most 100 units."
- Effect: The service checks each action on each unit. The list filters each change order by its units. The status codes follow decision 5. The entries of create and close follow decision 6. The expiry entry comes with the schedule in a later change.
- Conflict: none. The NEW `changeorder:comment` joins the roles with its first route, in `change-order-reviews`.

**ADR 210: The tool-neutral API: one prefix, resource paths, action names, versions and a style guide** (owner-tagged: decision 6).

- Decisions that apply: 3 (changed), 5 (current), 6 (current), 7 (current), 10 (current).
- Changed by: ADR 247 extends decision 3; ADR 286 changes words. Chain to the end: ADR 247, ADR 286.
- Current rule: this ADR, with ADR 247, 286.
- Quote: "An object of a namespace | `/api/dustpan/v1/namespaces/{namespace}/<collection>[/{id}]`, for example `.../namespaces/{namespace}/change-orders/{id}`"
- Quote: "Each route of the tool-neutral API that changes data (`POST`, `PUT`, `PATCH`, `DELETE`) accepts the header `Idempotency-Key`."
- Quote: "A request takes `pageSize` and `pageToken`. An answer holds the items and `nextPageToken`, which is empty on the last page."
- Effect: The paths are under `/api/dustpan/v1/namespaces/{namespace}/change-orders`. The create and the close take `Idempotency-Key`. The list pages with `pageSize`, `pageToken` and `nextPageToken`.
- Conflict: none.

**ADR 190: Change orders: one reviewed change across many units** (owner-tagged: decisions marked (owner)).

- Decisions that apply: 12 (changed).
- Changed by: ADR 299 changes decision 12 (a close of the review request closes the change order). Chain to the end: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401.
- Current rule: this ADR, with ADR 222, 225, 299, 300, 344, 365, 401.
- Quote: "The schedule `changeorder.reconcile` runs each hour. It expires idle change orders"
- Effect: This change does not add the schedule `changeorder.reconcile`. A later change adds it with its own housekeeping principal (issue #5456). Each answer shows the idle timeout and the expiry time. The close from a review request of ADR 299 is out of scope.
- Conflict: none.

**ADR 370: Housekeeping principals replace the namespace service principal** (owner-tagged: decisions marked (owner)).

- Decisions that apply: 2 (current).
- Changed by: ADR 394. Chain to the end: ADR 394.
- Current rule: this ADR, with ADR 394.
- Quote: "The housekeeping that no person configures runs as a built-in service principal of its purpose"
- Effect: The expiry of idle change orders is housekeeping. It cannot run as the server instance ID with no principal, so this change does not add it. A later change adds it with its own principal (issue #5456).
- Conflict: none, because the schedule is not in this change.

**ADR 394: Housekeeping grants follow each namespace, and each sweep has its own action** (owner-tagged: decisions marked (owner)).

- Decisions that apply: 2 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "Each sweep has its own narrow action"
- Effect: The expiry needs its own action, for example `changeorder:expire`, with a stored grant on each namespace. The later change of issue #5456 adds it.
- Conflict: none, because the schedule is not in this change.

**ADR 17: API, authorization and policy for every feature** (not owner-tagged).

- Decisions that apply: the list rule (current).
- Changed by: ADR 326 extends the route test. Chain to the end: ADR 326.
- Current rule: this ADR, with ADR 326.
- Quote: "A list returns only the objects that the caller can read, and says when it removed objects (RFC 40)."
- Effect: The list answer holds the NEW field `leftOut`, the count of change orders on the page that the caller cannot read.
- Conflict: none.

**ADR 250: Defense in depth for security code** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "Each layer must stop the attack alone, without help from the others."
- Effect: The handler checks the path, the body and the actions. The service checks the actions on each unit again, the agent and the author. The domain values and the store check again.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Does a missing `changeorder:read` on one unit answer `404` or `403`? `404`, the same answer as an unknown ID. Main answers a read that the caller cannot do as an unknown object (`internal/api/drift/drift.go:168`), so the answer never tells that the change order exists. A missing write action answers `403` with the action, because ADR 197 decision 5 says "each one names the object and the one action that helps".
- Who is the subject of an expiry entry? Not in this change. The owner chose to take the schedule out of this change (option B), because the instance ID is not a principal and has no grant (ADR 370 decision 2, ADR 394 decision 2). The later change of issue #5456 gives the expiry its own housekeeping principal.
- Can a create tell that a unit exists? No. A unit that the caller cannot read gives the same `400` as an unknown unit ID, like `internal/api/drift/drift.go` does for one unit with its errNotFound. ADR 196 decision 9 gives the same rule for a change order: "So a caller cannot learn that the change order exists." A missing `changeorder:author` answers `403` only after the read check of each unit passes.
- Does an agent reference reach the service? Not in this change. The REST API gives no agent reference, and ADR 190 decision 14 says "The agent tool set of ADR 122 has no tool for change orders." The kind `agent` of the principal carries the rule.
- How does an entry list the units? In its changes, one change with the key `unit.NNN` for each unit (`unit.000` and on), with the unit ID and the unit reference, in the order of the unit IDs. The entry also has the change order ID and the revision number as changes. The object is the namespace.

Drafted by the PM from ADR 197, ADR 210 and ADR 190.
SECURITY: this change is security code (ADR 250). It decides who can create, read and close a change order. Each layer has its own hostile table, and each guard has a removal test. Review: a cheap-model review of the change, a Claude review for security (rev2), and the Opus review of the stack.
