## Context

Path sets are stored objects at four scopes. The fact producer reads the changed paths of a change order and computes touches and only for each in-scope set. Absent, truncated or stale data gives typed missing facts.

## Decisions

1. **Path set as a checked value.** `gate.PathSet` is an exported type of the store port on main, as each gate configuration object is. `PathSet.Validate` checks the ID grammar, 1 to 64 patterns, the size and the glob grammar. The service and the store each call it. The store checks the shadow rule in the transaction of the write. Saves carry a version; a stale one gives 409.
2. **Producer computes facts.** Touches and only are computed in the pkg/gate producer on a checked `changedPaths` value. No new tool and no custom analyzer.

3. **The reads of a gate come from the policy.** The save finds the names of path sets in the text, checks the policy with these names in the schema, and keeps a name only when the policy does not pass without it. The store refuses a name that does not resolve in the transaction of the write. A form that the server does not see is not in the schema, so the engine refuses it. The engine port does not change.
4. **A path is refused, not repaired.** A path that is not clean makes the facts unavailable, because a repaired path could match another set than the file does.

## Structure

`gate.PathSet` with `Validate`; fact input is the unexported `changedPaths` of `pkg/gate` built only from a clean and complete path list. Gates reference sets by the ID of the set in the scope.

## Risks

- Glob dialect drift between docs and code.
- Truncated path lists read as complete.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | Checks ID, pattern count, shadow rule and serializes concurrent saves. | Save 0 patterns, 65 patterns, a bad ID and a reused wider ID; each is refused. Race two saves of one ID. |
| service | Checks the grant on the scope object and writes an audit entry, with a denial entry on 403. | Read, list and write with no grant; each gives 403 and a denial entry. |
| HTTP handler | Checks size caps and If-Match, and maps missing or truncated paths to available false. | Send an oversize document and a stale If-Match; each is refused. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
 participant C as admin
 participant H as handler
 participant S as service
 participant P as store
 C->>H: PUT path set
 H->>S: check grant
 S->>P: store set
 S-->>C: audit entry
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/gate]
```

New imports of this change (each one allowed by the module rules):

- None. `internal/api/server` imports `pkg/gate` on main.

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| fail-closed on missing | 100 | percent refusals | built-in template that needs path facts with no path list |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph Client[Client zone]
C[Administrator]
end
subgraph Server[Server zone]
H[Handler]
S[Service]
A[Audit log]
end
subgraph Data[Data zone]
P[Store]
end
C --> H
H --> S
S --> P
S --> A
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| HTTP boundary | T | A caller sends oversize patterns or tampered paths. | boundary check | Reject unauthenticated requests before the body is parsed. | Send a save with no credential; expect 401. |
| HTTP boundary | T | A caller sends oversize patterns or tampered paths. | encode or contain | Refuse a changed path that is not clean and match patterns with a glob matcher only; patterns never reach a shell or SQL text, and store writes use placeholders. | Send paths with dot-dot, backslash and absolute forms and a pattern with SQL text; expect a refusal of the pattern, path facts with available false for the paths, and no injection. |
| HTTP boundary | T | A caller sends oversize patterns or tampered paths. | limit | Check pattern size, count and If-Match. | Send 65 patterns and an oversize set; expect 422. |
| HTTP boundary | T | A caller sends oversize patterns or tampered paths. | authorize at point of use | Check the grant on the scope before storage. | Save with no grant; expect 403. |
| HTTP boundary | T | A caller sends oversize patterns or tampered paths. | fail closed | Answer 500 on store errors, with no detail of the error, and store nothing. | Break the store during a save; expect no set on read. |

## Contracts

**gate.PathSet**

- Invariant: ID matches the gate ID grammar.
- Invariant: Pattern count stays 1 to 64.
- Invariant: A narrower scope never reuses a wider scope ID.
- `Validate`: post: returns nil, `gate.ErrInvalid` or `gate.ErrLimit`.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Compute path facts | Set deleted between plan and evaluation. | Plan again. | Path facts carry available false. |
