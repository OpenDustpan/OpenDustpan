## Context

The SCIM adapter is not on main. The sign-in service calls the one function at sign-in (`internal/signinsvc/service.go`, `applyGroups`). This change adds the closed rule and the protected rule to the one function, with their tests. The SCIM parts, the SCIM token alerts and the alert on a change of the sign-in settings moved out (see the proposal).

## Decisions

1. **One membership function.** Use the existing `GroupClaimApplier.ApplyGroupClaims`. Do not add a second function. It takes the principal, the group values, the source scim, claim or ldap, and the provider or token ID. A refused add goes into `GroupClaimResult.Refused` with one audit entry that names the rule.
2. **Closed first, then protected.** `run.add` reads the closed switch of the group in the write transaction, and a closed group refuses. Then a protected group refuses. The Applier gets the protected check as an injected function over `access.ProtectedGroups`, and an error of the check counts as protected. Otherwise the add is accepted with its source. A local membership keeps its source and one audit entry names both sources. The exceptions for a trusted group and for full sync, and "closed wins over trust and full sync", come with let-group-trust-identity-provider.
3. **One transaction with audit.** Flags, rows and audit entries share one transaction snapshot per request. An audit failure ends the change with no row.

## Structure

The rules stay in `internal/store/groupclaims`. `groupclaims.Tx` gets one read of the closed switch of a group, and each dialect (`internal/store/sqlite/group_claims.go`, `internal/store/postgres/group_claims.go`) supplies its query. No new port: the conformance suite `RunGroupClaims` checks both dialects.

## Risks

- Adapters that bypass the one function bring back divergent behavior.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The applier checks closed first, then protected, before any write. | Add to a protected group, to a closed group and to a group whose protected check fails; each is in Refused with no row. |
| service | The rules in `internal/store/groupclaims` refuse in the write transaction and audit in the same transaction. | Remove the port check and show the rules still refuse; fail the audit write and show an error and no row. |
| sign-in service | The sign-in service treats a refused add as no membership and goes on with the sign-in. | Send a claim for a protected group and show a sign-in with no new membership. |

## Diagrams

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/principal]
```

States on main in the touched packages:

```mermaid
stateDiagram-v2
active
suspended
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Membership function latency | 50 | milliseconds, 95th percentile | one add of up to 100 groups on SQLite and PostgreSQL |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
 subgraph External[Identity provider]
 IDP[claim source]
 end
 subgraph Server[OpenDustpan server]
 S[Sign-in service]
 P[pkg/principal function]
 end
 subgraph Data[Database]
 DB[(memberships and audit)]
 end
 IDP --> S --> P --> DB
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Identity provider to server | E | The identity provider adds itself or a person to a protected group. | boundary check | The constructor accepts only the sources scim, claim and ldap and a non-empty provider or token ID. | Call the function with an unknown source and an empty ID and show a refusal with no row. |
| Identity provider to server | E | The identity provider adds itself or a person to a protected group. | encode or contain | Group IDs are bound as SQL placeholders and checked to belong to the home of the principal. | Send a group ID of another home and a quote-laden ID and show no row. |
| Identity provider to server | E | The identity provider adds itself or a person to a protected group. | limit | One request holds at most 100 group values. | Send 101 values and show a refusal with no row. |
| Identity provider to server | E | The identity provider adds itself or a person to a protected group. | authorize at point of use | The function refuses protected and closed groups in the write transaction. | Add to a protected group and to a closed group and show no row. |
| Identity provider to server | E | The identity provider adds itself or a person to a protected group. | fail closed | An audit failure ends the change. | Fail the audit write and show an error and no row. |
| Identity provider to server | R | A refused or accepted change leaves no record. | boundary check | The constructor requires a source and a provider or token ID for each audit entry. | Build a change with no source and show a refusal. |
| Identity provider to server | R | A refused or accepted change leaves no record. | encode or contain | Audit fields are bound as placeholders and CR and LF are removed from log text. | Use a group name with CR and LF and show a clean log line. |
| Identity provider to server | R | A refused or accepted change leaves no record. | limit | One audit entry per change, with a size limit on its fields. | Send a 1 MB group name and show a refusal. |
| Identity provider to server | R | A refused or accepted change leaves no record. | authorize at point of use | The audit write runs under the same checked change in the transaction. | Write the audit entry for a refused group and show it names the rule. |
| Identity provider to server | R | A refused or accepted change leaves no record. | fail closed | The audit entry shares the transaction with the membership. | Fail the audit write and show no membership. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Refused group claim | Audit write fails. | The sign-in fails with an error. | No state change. |
