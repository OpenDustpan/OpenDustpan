## Context

SCIM is a provisioning adapter behind a port. It writes persons, groups and memberships and never issues sessions or tokens.

## Decisions

1. **One service owns the writes.** The service creates persons by stable subject with source scim, maps group values through the same claim rule, and calls the one membership function in one transaction. The adapter maps wire fields only.
2. **Disable first.** A DELETE or active false disables the person, adds 1 to the session generation and disables tokens. With the setting on, it revokes them. The break-glass guard refuses the last enabled break-glass principal with 409.

3. **Atomic PATCH, Bulk status per operation.** (Moved from one-membership-function-identity-provider.) The service applies all operations of a PATCH in one transaction through the one membership function; one refusal ends the request with no row. A Bulk request commits each accepted operation and answers a status for each operation.
4. **Credential alerts.** (Moved from one-membership-function-identity-provider.) A create, rotate or revoke of a SCIM credential needs server:manage-sign-in and a fresh authentication inside the one window. It writes an audit entry and a WARN line in the same transaction as the change. An audit failure ends the change with 500 and no row. 168 hours before expiry, the server writes one alert for each credential and expiry value, and a stored alert record stops a second alert after a restart.

## Structure

The unexported type scimRequest is made only by NewScimRequest, which checks the subject, the group ID and the size. The store never sees raw SCIM input.

## Risks

- A client mass-disables users: the rate limit and the audit bound it.
- Two creates race on one subject: a unique index lets one win.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler | A SCIM-scoped bearer credential on each route. | Send create with no token, a wrong token and an admin token without SCIM scope. Each gives 401 and no row. |
| Service | Strict decode, field allowlist and size limit in the constructor. | Send extra fields, an oversize body and a bad subject. Each is refused. |
| Port adapter | The store checks the namespace fence in the same transaction. | Call the store with a fence of another namespace. The write is refused. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
 participant C as SCIM client
 participant R as Routes
 participant S as Service
 participant D as Store
 C->>R: DELETE user
 R->>S: remove
 S->>D: disable, bump generation, audit
 D-->>S: ok
 S-->>C: 204
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| recoverability | 100 | percent of SCIM removals visible in the audit export on the next read | each SCIM disable and revocation |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
 subgraph External
 C[SCIM client]
 end
 subgraph Server
 R[SCIM routes] --> S[Service] --> D[(Store)]
 end
 C --> R
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| SCIM routes | S | A caller without the SCIM credential writes users or disables accounts. | boundary check | Strict decode and an allowlist of fields. | Send extra fields and an oversize body. Each is refused. |
| SCIM routes | S | A caller without the SCIM credential writes users or disables accounts. | encode or contain | The store uses placeholders only. The filter parser accepts an allowlist of attributes and characters and builds no SQL text from the filter. | Send a filter with a quote, a SQL fragment and a line break. The server answers 400 and the tables stay unchanged. |
| SCIM routes | S | A caller without the SCIM credential writes users or disables accounts. | authorize at point of use | SCIM-scoped bearer credential on each route. | Send an admin token without SCIM scope. The server answers 401. |
| SCIM routes | S | A caller without the SCIM credential writes users or disables accounts. | limit | A rate limit on DELETE for each credential. | Send a burst of DELETEs. The excess gets 429. |
| SCIM routes | S | A caller without the SCIM credential writes users or disables accounts. | fail closed | An unknown credential or value is denied and audited. | Send an unknown credential. The server answers 401 and writes an audit entry. |
| SCIM routes | D | A client floods the server with an expired credential. | limit | One audit entry for each credential and expiry value. | Use an expired credential 1000 times in one minute. Each use is refused and one audit entry is written. |
| Credential routes | S | A caller without server:manage-sign-in or without a fresh authentication changes a SCIM credential. | authorize at point of use | The action check and the fresh check on each route. | Send a token without the action, then one without a fresh step. Each gets 403. |
| Credential routes | R | A credential change leaves no record. | fail closed | The audit entry is in the same transaction; an audit failure ends the change. | Make the audit write fail. The server answers 500 and the credential stays the same. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| DELETE user | A burst above the limit. | Retry after the window. | The excess users stay enabled. |
| POST user | Two creates race on one subject. | Read the user list and retry. | One row exists. |
| PATCH group | One operation is refused. | Remove the refused operation and send again. | No operation is committed. |
| Credential change | The audit write fails. | Retry when the audit store is back. | No credential change. |
| Expiry alert | The server restarts after the alert. | None. | The stored alert record stops a second alert. |
