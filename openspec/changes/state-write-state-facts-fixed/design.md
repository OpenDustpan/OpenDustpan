## Context

The state.write guard, record writer and access check live in pkg/gate.

## Decisions

1. **Facts from the states.** Build facts from the old and new state of the operation. An unreadable or client-encrypted body gives available false with a reason.
2. **Records.** Write the allow record with the step. Write a refusal record in its own transaction. If it cannot commit, fail closed. When the namespace store is not available, each API answers 503 with a retry time. Any other failure to decide or to record has the code `gate.unavailable`.
3. **Limits.** Wire the limited authorizer on every route for all object kinds. A comparison of more than 100000 instances fails with `gate.limit`. An approval default does not apply at state.write.
4. **No lockout.** The save of a limit asks the engine whether a person can still manage the gates of the scope: first for the limit alone, then for each person who holds the action through a stored grant, next to the stored limits. The write compares the stored limits again in its transaction (`gate.CheckedObjects`), so two saves at the same time cannot leave nobody together. A later change of a grant or a group is out of its reach; a break-glass session is the way out.

## Structure

The unexported guard type of pkg/gate is built only by its constructor, which checks that the fact schema, the record store and the authorizer are set.

## Risks

- Large states raise fact build time; the limit is 100000 instances.
- A concurrent write changes the stored state; the fence rolls back the step and its record.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The fact builder maps encrypted bodies to available false and refuses a comparison above the limit. | Send a client-encrypted state and a state above 100000 instances. |
| service | The service writes step and allow record in one transaction. | Lose the fence before commit; nothing commits. |
| service | The save of a limit refuses one that leaves no person who can remove it. | Save `forbid (principal, action, resource);`; nothing is stored. |
| HTTP handler | The handler runs the limited authorizer. | Call a route with a forbid limit; it returns 403 gate.limited. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant CLI
participant H as state write route
participant G as gate service
participant S as store
CLI->>H: write state
H->>G: evaluate facts plus limits
G->>S: commit step plus allow record
S-->>CLI: committed or refused with record ID
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/gate]
P2[internal/api/pulumi]
P2 --> P1
```

New imports of this change (each one allowed by the module rules):

- `internal/api/tfe` imports `pkg/gate`

States on main in the touched packages:

```mermaid
stateDiagram-v2
state
state_import
valid
invalid
state_write
```

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> allowed
[*] --> denied
allowed --> committed
allowed --> rolledback
denied --> refused
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| counted resources per evaluation | 100000 | entries | state.write fact document |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
 subgraph B1[CLI to server]
  C[CLI] --> H[state.write handler]
 end
 subgraph B2[service to store]
  H --> G[gate service]
  G --> S[(store)]
 end
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| CLI to server | E | A caller with grants but a forbid access limit writes state. | boundary check | The handler allowlists the operation kind. | Send an unknown kind; it is rejected. |
| CLI to server | E | A caller with grants but a forbid access limit writes state. | encode or contain | The record holds facts and a SHA-256, no raw state. | Inspect the record for raw bytes. |
| CLI to server | E | A caller with grants but a forbid access limit writes state. | limit | A comparison above 100000 instances fails. | Send a state above the limit; the write is refused with no panic. |
| CLI to server | E | A caller with grants but a forbid access limit writes state. | authorize at point of use | The limited authorizer runs before the call. | Call with a forbid limit; 403 gate.limited. |
| CLI to server | E | A caller with grants but a forbid access limit writes state. | fail closed | A record store failure refuses the write (decision 2). | Break the record store in both ways of decision 2; each call is refused with its own answer and no state changes. |

## Contracts

**gate decision record**

- Invariant: An allow record commits only with its step.
- `State facts from both states`: pre: The caller holds the old and new states.. Post: The facts hold state.available and a reason when the body is missing..

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Commit step with allow record | Fence lost | No retry; roll back. | No step and no record committed. |
| Write refusal record | Store write fails | Refuse as decision 2 says. | No state changed. |

## Change impact (computed from main)

Tests:

- `pkg/gate/gate_test.go` names `gate.ErrRuleFailed`
- `pkg/gate/statewrite_test.go` names `gate.ErrRuleFailed`
- `internal/policy/policytest/mem_test.go` names `gate.ErrRuleFailed`

ADRs:

- `docs/adr/0114-the-policy-port-and-its-default-adapters.md` names `gate.ErrRuleFailed`
- `docs/adr/0112-blueprints-the-document-versions-and-expr.md` names `gate.ErrRuleFailed`
- `docs/adr/0230-gate-configuration-actions-routes-errors-and-audit.md` names `gate.ErrRuleFailed`
