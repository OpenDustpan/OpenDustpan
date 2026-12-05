## Context

A unit made from a blueprint carries a time to live. The server warns once before expiry, then creates a destroy job on a runner in the same transaction as the expiry state change. A unit with an approval rule waits on its review request before the destroy job is created. RFC 43 is a draft, so this step proves the behavior that this design gives.

## Decisions

1. **Expiry as checked value.** Store expiry as unexported expiresAt plus warned flag plus extension count behind constructor NewLifetime. The constructor rejects missing time, zero time, negative duration, past time, and time past the namespace maximum from create plus one 7 day extension, and an empty or unknown afterDestroy, and normalizes to Unix milliseconds. Stored references use the stable ID of the unit and the stable ID of the job.
2. **Destroy as a normal job.** Run the destroy through the existing job path with the same tool, executor, pool, and gates as any other destroy, under the namespace service principal with an audit entry that names actor expiry, job ID, and reason. Expiry tick locks the unit row, then expiry tick and job create commit atomically. Extend is allowed in active and in approval wait before job create; extend after job create is refused with 409 destroy in progress.
3. **Warning sent once with key.** Send the warning with a per-unit idempotency key of unit ID plus expiry time. BuildWarning makes the payload with unit ID, expiry time, extend next step and review request next step. Persist the warned flag after a successful sink accept only. On extend the warned flag clears and the key changes, so one new warning goes for the new expiry.
4. **Limits and the maximum time to live (ADR 360 decision 2; ADR 407 Q43-2, owner, 2026-12-05).** The namespace maximum is the namespace setting `ephemeralTimeToLive` (NEW field of `unitsettings.NamespaceDefaults`, pkg/unitsettings/unitsettings.go:151), default 30 days (2592000000 ms). The setting accepts a value from 1 hour to 365 days; the server refuses each other value with 422. GET /api/dustpan/v1/namespaces/{namespace}/settings/unit-defaults shows its effective value, the default included. The maximum holds for every principal, administrators included. No grant and no role skips it. To keep a unit longer, an administrator raises the setting, and that change writes its own audit entry with the old value, the new value and the actor. One extension of 7 days (604800000 ms) per unit; each extension is an audited action that names its actor. A warning goes out 24 hours (86400000 ms) before expiry. When the time to live is 24 hours or less, for example under a namespace maximum of 1 hour, the warning goes out at create. A lower maximum does not change the expiry of an existing unit. The new maximum applies only to a new unit and to an extension. The unit read shows the stored expiry, and the unit defaults read shows the new maximum. At most 5 destroy attempts with exponential backoff, then the state expiry-failed with an alert. The destroy never approves itself. Benchmark: the auto-destroy of TFC ephemeral workspaces and Pulumi stack TTLs, both configurable with a default; separation of duties for the destroy approval (SOC 2 CC8.1). The 365 day ceiling of the setting is a product manager limit (rule 16) that keeps the value bounded.
5. **`afterDestroy` is required (ADR 407 Q43-1, owner, 2026-12-05).** Each ephemeral unit carries the unit setting `afterDestroy` with the value `keep` or `delete` (RFC 43 decision 11). The server has no default for it, at the namespace or in code. One rule applies to a blueprint: a blueprint can carry an explicit value of `afterDestroy`, which its author writes. The server copies that value onto the unit at create. A value in the request replaces the blueprint value. The server never fills the value itself. The server refuses a create, and a setting change, that leaves it empty or gives another value, with 422 after-destroy required. The error names the field and both values. The unit read shows the value and its source, `request`, `blueprint` or `review-units-setting` (decision 6). ADR 407 leaves open whether a blueprint can give the value. The owner decided it: "The blueprint may carry an explicit afterDestroy" (owner, 2026-12-05). The blueprint field `afterDestroy` is optional and has no default. An absent value stays absent in the store, on read and on a copy into a new blueprint version. A blueprint save with a value other than `keep` or `delete` gets 422 and stores nothing. The audit entry of a blueprint save names its author. A later change of the value through the unit settings route (PUT /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/settings) sets the source to `request`, because the value comes from a request body. That change writes an audit entry with the old and the new value. A DELETE of the unit settings (DELETE /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/settings) keeps the stored `afterDestroy` and its source. That DELETE gives each other field its namespace or built-in value again, but `afterDestroy` has no built-in value. A blueprint change does not change existing units. With `keep`, the unit stays with an empty state and its expiry is cleared. A kept unit is then an ordinary unit: no expiry, no warning, and no destroy at expiry. An apply on it needs the normal apply action, as on any other unit. With `delete`, the server soft deletes the unit after the destroy succeeds (ADR 47).
6. **Origin (owner, 2026-12-05).** One ephemeral-unit model has two origins. The origin `blueprint` is a unit that a Developer starts through the create route. The origin `review-request` is a unit that the server starts when a review request opens. Each unit stores its origin kind and the stable ID of its origin: the blueprint version ID, or the review request ID. The unit read shows both. The create route makes the origin `blueprint` only. Its body has no `origin` field, and the strict decode refuses an unknown field with 422. Only the service call `StartForReviewRequest` (NEW) makes the origin `review-request`. No route calls it. The change `review-units-for-review-requests` calls it. The time to live and `afterDestroy` of that origin come from its caller, with the source `review-units-setting`. The namespace maximum and the runner pool check apply to both origins. The service call `End` (NEW) ends a unit before its expiry, with a reason. It uses the destroy path of the expiry: the same job, approval wait, retry bound, audit entry and `afterDestroy`. For the origin `review-request`, the time to live is a safety net. A person can extend such a unit, but cannot remove its expiry: the server refuses with 409 `ephemeral.review-request-origin` and names the review request. Benchmark: GitLab review apps and Heroku review apps use one app model, with a pull request as one trigger.

## Structure

Type lifetime with unexported expiresAt, warned flag, extension count and afterDestroy, and constructor NewLifetime. NewLifetime takes the namespace maximum as an argument and refuses an empty or unknown afterDestroy. Type afterDestroy is a string-literal type with the two values `keep` and `delete` and no zero value that the server accepts. Limits: the maximum time to live is the namespace maximum per unit from create, 30 days (2592000000 milliseconds) by default. At most 1 extension of 7 days (604800000 milliseconds) per unit. At most 5 destroy attempts per expiry. At most 1 warning per unit per expiry time. Only the constructor makes a value, and it checks that the time is in the future and inside the maximum. Stored references use the stable ID of the unit and the stable ID of the job.

Type origin (NEW file internal/ephemeral/origin.go) has the unexported fields kind and id. Kind is a string-literal type with the two values `blueprint` and `review-request`. The constructors `NewBlueprintOrigin` and `NewReviewRequestOrigin` refuse an empty ID. No zero value is valid. `End(ctx, unitID, reason)` (NEW) moves an active unit to the destroy path and is a no-op on a unit that is already in it.

## Risks

- A destroy runs without approval on a unit that needs approval.
- An administrator keeps a unit past the namespace maximum without a recorded change of the maximum.
- The server guesses what to do with a unit after the destroy because `afterDestroy` is empty.
- A unit stays past expiry when no runner claims the destroy job.
- A warning never arrives before the destroy or arrives twice.
- A caller forges the origin `review-request` through the API, or a person removes the safety net of a review unit.

## Diagrams

Today: `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit}` on main (from the route table and the handler body, route row internal/api/objectcontext/routes.go:88, handler internal/api/objectcontext/serve.go:39).

```mermaid
sequenceDiagram
participant C as Client
participant R as GET route
participant H as readContext
participant AZ as Authorizer
C->>R: GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}
R->>AZ: no action (ScopeAuthorized)
R->>H: readContext
H-->>C: answer
```

After this change:

```mermaid
sequenceDiagram
Developer->>Server: request unit with time to live
Server->>Sink: warning 24 hours before expiry
Server->>Runner: destroy job at expiry
Runner->>Server: destroy complete
Server->>Developer: afterDestroy keep: unit with empty state; delete: unit gone from unit list
```

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> active
active --> warning_sent
active --> expiry_expired: End
warning_sent --> expiry_expired: End
warning_sent --> expiry_expired
expiry_expired --> destroy_waiting
expiry_expired --> destroyed
destroy_waiting --> destroyed
destroy_waiting --> expiry_cancelled
expiry_expired --> expiry_failed
expiry_expired --> expiry_complete
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| timeliness | 24 hours before expiry within 5 minutes | hours | per ephemeral unit |
| timeliness | destroy job starts within 5 minutes after expiry | minutes | per expired unit |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph Client[Developer client]
C1[API caller]
end
subgraph Server[Server process]
S1[Handler]
S2[Service]
S3[Expiry store]
end
subgraph RunnerNet[Runner]
R1[Runner claim]
end
subgraph Sink[Webhook sink]
W1[Sink endpoint]
end
C1-->|HTTPS| S1
S1-->S2
S2-->S3
S2-->R1
S2-->|warning| W1
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Developer client to server handler | S | A caller forges expiry or approval to keep a unit or to destroy a unit without grant. | boundary check | Allowlist time-to-live shape and reject missing, zero, or past time with 422. | Send missing and negative TTL directly to the handler; handler returns 422 and fails if guard removed. |
| Developer client to server handler | S | A caller forges expiry or approval to keep a unit or to destroy a unit without grant. | encode or contain | Encode expiry as Unix milliseconds with stable ID of the unit in storage. | Send hostile expiry string; stored value stays numeric and test fails if encode removed. |
| Developer client to server handler | S | A caller forges expiry or approval to keep a unit or to destroy a unit without grant. | limit | Limit time to live to the namespace maximum plus one 7 day extension, for every principal, and limit extend to one. | Request a TTL past the maximum as a principal with every grant of the namespace; service refuses and test fails if limit removed. |
| Developer client to server handler | T | A caller leaves `afterDestroy` empty so that the server picks a fate for the unit. | boundary check | Allowlist `afterDestroy` to `keep` and `delete`; reject empty and unknown values with 422. | Send an empty and an unknown `afterDestroy` directly to the handler, the service and NewLifetime; each refuses and each test fails if its guard is removed. |
| Administrator to namespace settings | E | An administrator keeps a unit past the maximum with no record. | fail closed | A change of `ephemeralTimeToLive` writes its audit entry in the same transaction; on an audit write error the change is refused. | Make the audit append fail; the setting keeps its old value and test fails if guard removed. |
| Developer client to server handler | S | A caller forges the origin `review-request` through the create route. | boundary check | The create body has no `origin` field; the strict decode refuses it with 422. | Send a create with `origin: review-request` directly to the handler; handler returns 422 and fails if the strict decode is removed. |
| Developer client to server handler | S | A caller forges the origin `review-request` through the create route. | encode or contain | Only `NewReviewRequestOrigin` makes the kind, and only the service call `StartForReviewRequest` uses it. | Call the service create with a review-request origin value; service refuses and test fails if the guard is removed. |
| Developer client to server handler | E | A person removes the expiry of a unit of the origin `review-request`. | fail closed | Refuse remove-expiry for that origin with 409 `ephemeral.review-request-origin` and write the denial to the audit log. | Call remove-expiry on such a unit directly on the handler and the service; each refuses and each test fails if its guard is removed. |
| Developer client to server handler | S | A caller forges expiry or approval to keep a unit or to destroy a unit without grant. | authorize at point of use | Check create on collection and manage or approve on unit at point of use. | Call extend without manage grant directly on handler; handler returns 403 and fails if guard removed. |
| Developer client to server handler | S | A caller forges expiry or approval to keep a unit or to destroy a unit without grant. | fail closed | Deny on unknown value and write denial to audit log. | Send unknown expiry shape; handler denies with 422 and fails if guard removed. |
| Server to webhook sink | T | A warning is lost or doubled so the Developer misses the extend step. | boundary check | Check warning payload shape at sink boundary and reject unknown fields. | Send malformed warning payload to sink client; client rejects and test fails if guard removed. |
| Server to webhook sink | T | A warning is lost or doubled so the Developer misses the extend step. | encode or contain | Idempotency key of unit ID plus expiry on each warning. | Replay warning send twice; sink keeps one entry and test fails if key removed. |
| Server to webhook sink | T | A warning is lost or doubled so the Developer misses the extend step. | limit | Retry warning until sink accept with warn window of 24 hours. | Drop first sink accept; service retries and test fails if retry removed. |
| Server to webhook sink | T | A warning is lost or doubled so the Developer misses the extend step. | authorize at point of use | Check sink allowlist for the namespace before send. | Send warning to unlisted sink host; service denies and test fails if guard removed. |
| Server to webhook sink | T | A warning is lost or doubled so the Developer misses the extend step. | fail closed | Persist warned flag only after sink accept. | Crash before accept; warned stays false and test fails if guard removed. |
| Server to runner | E | A destroy runs without approval or runs twice for one expiry. | boundary check | Validate destroy job fields at claim boundary and reject tool mismatch. | Claim destroy with wrong tool directly on runner handler; handler rejects and test fails if guard removed. |
| Server to runner | E | A destroy runs without approval or runs twice for one expiry. | encode or contain | Bind destroy job to stable ID of the unit and ID of the expiry. | Replay destroy job create twice; store holds one job and test fails if binding removed. |
| Server to runner | E | A destroy runs without approval or runs twice for one expiry. | limit | Bound destroy retry to 5 attempts with exponential backoff then expiry-failed. | Fail destroy 6 times; no sixth job is created and test fails if bound removed. |
| Server to runner | E | A destroy runs without approval or runs twice for one expiry. | authorize at point of use | Hold destroy in approval wait until review request approval by a principal other than the requester. | Release destroy with self approval; service denies and test fails if guard removed. |
| Server to runner | E | A destroy runs without approval or runs twice for one expiry. | fail closed | Create destroy job in the same transaction as expiry state change. | Crash between tick and job create; no orphan state and test fails if atomicity removed. |

## Contracts

**ephemeral lifetime**

- Invariant: Expiry is set at create and normalized to Unix milliseconds.
- Invariant: Warned flag sets only after sink accept.
- Invariant: Extension count is at most one.
- Invariant: afterDestroy is `keep` or `delete`, never empty.
- `NewLifetime`: pre: Expiry time is present and in the future, and afterDestroy is `keep` or `delete`. Post: Value holds expiresAt in Unix milliseconds inside the namespace maximum from create plus one 7 day extension.
- `MarkWarned`: pre: Sink accepted the warning.. Post: Warned flag is true..

**ephemeral origin**

- Invariant: Origin kind is `blueprint` or `review-request`, with a non-empty stable ID.
- Invariant: Only the service call `StartForReviewRequest` makes the kind `review-request`.
- `End`: pre: Unit is ephemeral. Post: Unit is on the destroy path of the expiry, with the reason in the audit entry; a second call changes nothing.

**expiry warning**

- Invariant: Warning carries unit ID, expiry time, extend next step, and review request next step.
- `BuildWarning`: pre: Unit has expiry time.. Post: Value holds unit ID plus expiry plus next steps..

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Warning before expiry | Webhook sink is down at warning time. | Retry warning with the same idempotency key until sink accept. | Unit stays active with warned false until accept. |
| Destroy at expiry | No runner claims the destroy job or the destroy fails. | Retry at most 5 times with exponential backoff, then mark expiry-failed and alert. | Unit stays in expiry-expired with the failed job visible, then expiry-failed after 5 failures. |
| Destroy at expiry | Server restarts mid-destroy. | Resume the stored destroy job with no second job. | Destroy continues from stored state. |
| Expiry tick | Two replicas tick expiry at the same time. | Row lock makes one winner; the loser reads the new state and skips job create. | One destroy job exists for the expiry. |

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407 decision 5): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the NEW sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409: 403, or 404 when the caller cannot read the namespace. The context API answers an object that the caller cannot read with the 404 of an unknown object (internal/api/objectcontext/objectcontext.go:149), so 403 is not the only denial.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the NEW code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`ephemeral-units`). The first change that lands adds the sentinel and the code. Each later change reuses them.
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request that sets up the feature. It runs again when the work is due, because a person can delete the last pool after the setup. A due check starts no job and writes an audit entry with the code.
