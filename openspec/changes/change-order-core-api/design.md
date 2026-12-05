## Context

ADR 197 gives the actions, the routes and the audit entries of change orders. ADR 210 gives the paths, `Idempotency-Key` and the style of lists. The NEW changes `change-order-core` and `change-order-core-store` give the domain values and the store. This change adds the service, the routes, the actions, the audit entries and the expiry schedule. It is security code (ADR 250): it decides who can create, read and close a change order.

## Decisions

1. **Two actions now.** The NEW `identity.ActionChangeOrderRead` (`changeorder:read`) and the NEW `identity.ActionChangeOrderAuthor` (`changeorder:author`) join the catalog of `identity.Actions` and the family `data`. The object of each one is each unit, and the namespace for a list (ADR 197 decision 1). The other three actions of ADR 197 decision 2 join with their first route, so no action exists that no route needs.
2. **Built-in roles by rule.** In `builtInActions`, each built-in role that holds `identity.ActionUnitRead` also gets the NEW `identity.ActionChangeOrderRead`, and each built-in role that holds `identity.ActionUnitRunPlan` also gets the NEW `identity.ActionChangeOrderAuthor`. One helper applies the rule to each role, so a new built-in role gets it too. The NEW test `TestChangeOrderActionsFollowUnitActions` checks the rule for each role of `access.BuiltInRoles`.
3. **The service checks each unit.** The NEW `changeordersvc.Service` checks the action on each unit with `identity.Authorizer.Authorize`, in the order of the unit IDs, and stops at the first refusal. For create it first checks `changeorder:read` on each unit of the request, then `changeorder:author` on each unit. For get and close it checks the units of the current revision. The handler checks the actions too. The service does not rely on the handler.
4. **Reads that the caller cannot do answer as unknown.** A get of a change order with a unit that the caller cannot read with `changeorder:read` gives the NEW sentinel `changeorder.ErrNotFound`, the same as an unknown ID. A close checks `changeorder:read` first, with the same answer. Then it checks `changeorder:author`, and a refusal gives `identity.ErrDenied`, which names the action. So a person who cannot read a change order never learns that it exists. A create follows the same rule for its units: a unit that the caller cannot read with `changeorder:read` gives the NEW sentinel `changeorder.ErrInvalid` with the same message and the same index as an unknown unit ID. Only after the read check of each unit passes, a missing `changeorder:author` gives `identity.ErrDenied`, which names the action. So a create never tells that a unit ID exists. The answer for an unknown ID, a unit of another namespace and an unreadable unit is the same, like `internal/api/drift/drift.go` does with its errNotFound.
5. **The list filters by each unit.** The service checks `changeorder:read` on the namespace. It then gets the scope of the caller with `identity.Authorizer.ListObjects` one time, and keeps a change order only when `identity.Scope.Contains` is true for each of its units. The NEW field `leftOut` of the answer counts the change orders of the page that the service left out. The store pages, so a page can hold fewer items than `pageSize`. The page token of the store goes on unchanged. With the `unit` filter, the service first checks `changeorder:read` on that unit. A refusal gives an empty answer with `leftOut` 0 and no `nextPageToken`, so the count never tells that change orders of that unit exist.
6. **The actor.** The service makes the NEW `changeorder.Actor` of `change-order-core` from the principal of the request. It reads the stable principal ID with `GetPrincipalBySubject`, like `pkg/preferences/service.go`. A principal with no stored record gets the NEW sentinel `changeorder.ErrInvalid` on a create and the NEW sentinel `changeorder.ErrNotAuthor` on a close, so the check fails closed. The kind of the actor is the kind of the principal. The agent reference of the actor is empty for each request of this change: the REST API has no agent reference, like `internal/api/jobs/start.go`, and the agent tool set has no tool for change orders (ADR 190 decision 14). So the kind `agent` carries the agent rule in this change, and the field stays for the agent tools of later changes (ADR 196 decision 8). The service calls the NEW `changeorder.CheckAgent` of `change-order-core` before each create and close, and before any store call.
7. **Audit entries in the transaction.** The service builds one entry and gives it to the store, which appends it in the transaction of the write (ADR 197 decision 6):
   - Create: the subject of the principal, the NEW action `changeorder:author`, the kind `change`, the object the namespace. The changes hold `changeOrder` (the ID), `revision` (`1`), `title`, and one `unit` for each unit, with the unit reference and the unit ID. The `unit` changes are in the order of the unit IDs, so a test can assert the list.
   - Close by an author: the same subject, action, kind and object. The changes hold `changeOrder` and `revision`, and the reason is in the field `Reason`.
   - Expiry: the subject is the instance ID that owns the durable claims of the server. Its actor has the kind `service` and no agent reference, and the service calls the NEW `changeorder.CheckAgent` with the NEW `changeorder.MethodExpire` before each expiry. The action is `changeorder:author`, the kind `change`. The changes hold `changeOrder`, `revision` and `idleDays`.
   An entry never holds the description. The title is in the create entry only.
8. **Denials.** Each refusal of the handler and of the service writes exactly one denial entry, as the drift handler does. The entry holds the action, the object and the outcome `denied`. The service writes it for its own refusals: a missing action on a unit, an unreadable unit of a create, an agent create or close, and a close by a person who is not an author. The handler does not write a second entry for a refusal of the service. A refusal that the CLI makes before it sends a request has no entry.
9. **Routes and errors.** The NEW `changeorders.Handler` serves the routes below. The create and the close take `Idempotency-Key`. The handler maps the sentinels to the status codes of ADR 197 decision 5, each with a NEW error code from the NEW file `internal/errcode/catalog_changeorder.go`. The message names the first bad field or the one action that helps.
10. **Expiry each hour.** The NEW durable kind and the NEW schedule `changeorder.reconcile` run each hour. The body lists the namespaces with `namespace.Service.List`. For each namespace it lists the change orders that are not terminal, page by page, and calls the NEW `changeorder.Store.Expire` of `change-order-core-store` with the fence of the namespace. The NEW `changeorder.ErrTransition` of `change-order-core` means a recent write and is not an error. Each other error is logged with the namespace and the ID, and the run goes on with the next change order.

## Contract

| Method and path | Reads | Actions | Answer |
| --- | --- | --- | --- |
| `POST /api/dustpan/v1/namespaces/{namespace}/change-orders` | `namespace:read` | `changeorder:author` on each unit | `201` with the change order and revision 1. Takes `Idempotency-Key`. |
| `GET /api/dustpan/v1/namespaces/{namespace}/change-orders` | `namespace:read`, `changeorder:read` on the namespace | none | `200` with `changeOrders`, `nextPageToken` and `leftOut`. Query: `state` (repeated), `unit` (a unit ID), `author` (a principal ID), `pageSize` (1 to 100, default 50), `pageToken`. |
| `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}` | `namespace:read`, `changeorder:read` on each unit | none | `200` with the change order and its current revision, and an `ETag`. |
| `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/close` | `namespace:read`, `changeorder:read` on each unit | `changeorder:author` on each unit | `200` with the change order. The body needs `reason` and `version`. Takes `Idempotency-Key`. |

- Create body: `title` (1 to 200 characters), `description` (at most 16 KiB), `units` (1 to 100 unit IDs). The service resolves each unit ID to its unit reference in the namespace of the path. An unknown unit ID, or a unit of another namespace, gives `changeorder.ErrInvalid` with the index of the unit. The body is read with a limit of 64 KiB and a strict decode.
- Change order answer: `id`, `namespace`, `title`, `description`, `state`, `version`, `creator` (`principalId`, `subject`), `authors`, `revision` (`number`, `units` with `unitId`, `tool` and `name`), `closure` (`by`, `reason`, `at`), `createdAt`, `updatedAt`, `idleTimeoutSeconds` and `expiresAt`. `idleTimeoutSeconds` is the effective idle timeout, 2592000 from `changeorder.DefaultIdleTimeout`. `expiresAt` is `updatedAt` plus the idle timeout, and is empty for a terminal state. Times are RFC 3339 in UTC.
- Status codes and NEW error codes:

| Sentinel | Status | NEW error code |
| --- | --- | --- |
| `changeorder.ErrInvalid` | 400 | `changeorder.invalid` |
| `changeorder.ErrReasonRequired` | 400 | `changeorder.reason-required` |
| `changeorder.ErrNotFound` | 404 | `changeorder.not-found` |
| `changeorder.ErrConflict` | 409 | `changeorder.conflict` |
| `changeorder.ErrTransition` | 409 | `changeorder.transition` |
| `changeorder.ErrFinished` | 409 | `changeorder.finished` |
| `changeorder.ErrApplying` | 409 | `changeorder.applying` |
| `changeorder.ErrNotAuthor` | 403 | `changeorder.not-author` |
| `changeorder.ErrAgentDenied` | 403 | `changeorder.agent-denied` |
| `changeorder.ErrLimit` | 422 | `changeorder.limit` |

- NEW files: `internal/changeordersvc/changeordersvc.go`, `internal/changeordersvc/audit.go`, `internal/changeordersvc/expire.go`, `internal/api/changeorders/changeorders.go`, `internal/api/changeorders/routes.go`, `internal/errcode/catalog_changeorder.go`, `pkg/dustpan/changeorders.go`.
- NEW `changeordersvc.Service` methods: `Create(ctx, p identity.Principal, ns namespace.Name, in CreateInput) (changeorder.Order, error)`, `Get(ctx, p identity.Principal, ns namespace.Name, id changeorder.ID) (changeorder.Order, error)`, `List(ctx, p identity.Principal, q changeorder.Filter) (ListResult, error)`, `Close(ctx, p identity.Principal, ns namespace.Name, id changeorder.ID, reason string, version int64) (changeorder.Order, error)` and `ExpireIdle(ctx, now time.Time) (ExpireResult, error)`. `CreateInput`, `ListResult` and `ExpireResult` are NEW types of the package.

## Structure

- The handler, the service, the domain values and the store each check the namespace, the actions or the values on their own. No layer relies on another.
- The route table is the one source of the patterns and their actions, as in the drift handler. The route test compares the table with the served patterns in both directions.
- No new tool and no custom check (ADR 364).

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler (`internal/api/changeorders`) | Path values on an allowlist; strict body decode with a size limit; `Idempotency-Key` on writes; the reads and actions of the route table; one 404 for an unknown or unreadable change order. | NEW `TestChangeOrderRoutesHostile`: a namespace name with a newline; an ID with a slash, a NUL or 300 characters; a body of 64 KiB plus 1; an unknown field; a title with a right-to-left mark; 101 units; a unit ID of another namespace; no token. NEW `TestRoutesEnforceTheChecks`: each route with each prefix of its checks. NEW `TestUnknownAndUnreadableAnswerAlike`: a get and a close of an unknown and an unreadable change order, and a create with an unknown unit ID, a unit of another namespace and an unreadable unit, give the same status, code and message. NEW `TestRefusedRequestWritesOneDenialEntry`: each refused route, the agent create and the agent close each write exactly one denial entry. |
| Service (`changeordersvc.Service`) | `changeorder:read`, then `changeorder:author`, on each unit; the agent check; the stable principal ID; the list filter by scope; the read check of the `unit` filter; one denial entry for each refusal. | NEW `TestServiceHostile`: an authorizer that refuses the last unit of 100; a create with one unit that the caller cannot read, which gives `changeorder.ErrInvalid` with the same message and index as an unknown unit ID; a create where the caller can read each unit and lacks `changeorder:author` on one, which gives `identity.ErrDenied`; an agent create and an agent close; a principal with no record; a principal with the same subject as the author but another ID; a list where the caller can read 1 of 2 units of a change order; a list with a `unit` filter on a unit that the caller cannot read, which gives an empty answer and `leftOut` 0. Each one also checks that the store saw no write. Each refusal case asserts exactly one denial entry with the action, the object and the outcome. |
| Audit entries | One entry in the transaction; no description; the reason in `Reason`; the `unit` changes in the order of the unit IDs. | NEW `TestAuditEntries`: the fields of each entry for create, close and expiry, the order of the `unit` changes, and no entry after a refused write. |
| Expiry (`changeorder.reconcile`) | The fence of each namespace; the domain value decides. | NEW `TestExpireIdleHostile`: a change order with a write 29 days ago stays; one in `applying` stays; a store error on one namespace does not stop the next one. |

Each guard has a removal test: remove the guard and its hostile test fails. The pull request body lists the guard and the test of each pair.

## Risks

- The create entry has no operation for each unit until `change-order-plans` adds it. No tag ships before that change, so no stored entry keeps the old shape.
- The list filter can give a page with fewer items than `pageSize`, or none. The answer says so in `leftOut`, and `nextPageToken` goes on.
