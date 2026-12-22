## Context

The pass logic and the store of the passes exist on main. This change adds the route that issues a pass, the two actions, the header on the state write routes and the check of a final gate.

## Decisions

1. **Single use.** One conditional update in one transaction marks the pass used when it is unused, unexpired and for the unit. This holds for each store.
2. **One place for the header.** The package `internal/api/stategate` admits each state write of each adapter. It reads the header of the request, so each adapter gives it the header values and none parses them. A header with two values or with a bad pass ID refuses the write with the kind `ErrInvalid`, 403 and an audit entry. The guard never sees it.
3. **The issue is a service.** `internal/gatepasssvc` checks the fresh step, the action, the holder, the record, the final gate and the unit again, after the route. A new caller of the service cannot skip one of them.
4. **The holder is the person of the refused write.** The service compares the stable ID of the principal with the record.
5. **A final gate of the installation.** The issue asks for `installation:break-gate-error` on the installation. The pass stores that answer in `passes_final`. The use refuses a pass without it, so a gate that becomes final after the issue is not passed.
6. **The stable ID of the unit.** A decision record names its unit by name. The issue reads the stable ID that the name has now, and the use compares stable IDs. A unit that is gone gets no pass.
7. **The first grant.** A granter must hold each action that it gives. No built-in role holds the two actions, so the bootstrap administrator makes the first grant.

## Structure

A pass has unexported fields, and only its constructor and the restore from a stored row make one. The constructor checks the reason, the 15-minute limit and the unit. The handler of the issue calls one service, which has one constructor that refuses a missing port.

## Risks

- A revoke of the grant after the issue does not end the pass. The limits are 15 minutes and one use.
- A unit that a person deletes and makes again with the same name gets the pass of the old decision record.
- The `cloud` block of OpenTofu and the Pulumi CLI cannot send the header.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | `stategate` accepts one pass ID of the allowed form only. The issue route accepts one record ID and one line of reason. | `TestAdmitRefusesABadPassHeader`, `TestIssueBreakGlassPassRefusesHostileInput` |
| fresh authentication | The route and the service each refuse a request with no fresh step. | `TestIssueRefuses` |
| authorize at point of use | The route table and the service each check the action. The service checks the final action. | `TestIssueRefuses`, `TestIssueForAFinalGate` |
| encode or contain | The audit entry of the issue holds the reason as one line of plain text. | `TestEntryTextIsOneSafeLine` |
| limit | Single use, 15 minutes and one unit, checked in the store transaction. | Two parallel uses: one succeeds. |
| fail closed | An unknown pass or a store error is refused and audited. | A random pass gives 403 and an audit entry. |

## Diagrams

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[internal/api/server] --> P2[internal/gatepasssvc]
P2 --> P3[pkg/gate]
P4[internal/api/tofuhttp, tfe, pulumi, inventory] --> P5[internal/api/stategate]
P5 --> P3
P6[internal/store/gatestore] --> P3
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Pass lifetime | 15 | minutes | each break-glass pass |
| Pass use | 1 | use | each break-glass pass |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
 subgraph Client[Client trust boundary]
 C[Caller]
 end
 subgraph Server[Server trust boundary]
 R[Route]
 G[Gate]
 end
 subgraph Data[Storage trust boundary]
 S[(Store)]
 end
 C -->|pass| R
 R --> G
 G --> S
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| HTTP route | E | A caller reuses or forges a pass to write state past a failed gate. | boundary check | The handler accepts a pass ID of the allowed form only. | A pass of wrong form gives 403. |
| HTTP route | E | A caller reuses or forges a pass to write state past a failed gate. | encode or contain | The store reads the pass by placeholder query only. | A pass with SQL text finds no row and gives 403. |
| HTTP route | E | A caller reuses or forges a pass to write state past a failed gate. | limit | Single use, 15 minutes and one unit in the store transaction. | A pass on another unit is refused. |
| HTTP route | E | A caller reuses or forges a pass to write state past a failed gate. | authorize at point of use | Unit and single-use check at the write. | A reused pass is refused. |
| HTTP route | E | A caller reuses or forges a pass to write state past a failed gate. | fail closed | An unknown pass or a store error is refused and audited. | A random pass gives 403 and an audit entry. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Mark pass used | The store transaction fails. | The caller asks for a new pass. | No state is written. |
