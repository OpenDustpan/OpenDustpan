## Context

Sign-in claim adapters and the SCIM adapter are not on main. This change lands the domain function, its tests, and the guard on the configuration routes that exist.

## Decisions

1. **One membership function.** Use the existing `GroupClaimApplier.ApplyGroupClaims`. Do not add a second function. It takes the principal, the group values, the source scim, claim or ldap, and the provider or token ID. A refused add goes into `GroupClaimResult.Refused` with one audit entry that names the rule. The SCIM adapter maps a refused group to its SCIM error.
2. **Closed first, then protected.** `run.add` reads the closed switch of the group in the write transaction, and a closed group refuses. Then a protected group refuses. The Applier gets the protected check as an injected function over `access.ProtectedGroups`, and an error of the check counts as protected. Otherwise the add is accepted with its source. A local membership keeps its source and one audit entry names both sources. The exceptions for a trusted group and for full sync, and "closed wins over trust and full sync", come with let-group-trust-identity-provider.
3. **One transaction with audit.** Flags, rows and audit entries share one transaction snapshot per request. A SCIM PATCH is atomic: all operations apply or none. A SCIM Bulk request gives a status for each operation.
4. **Alert channel.** Each configuration change writes an audit entry and a WARN line with the injected logger. The scheduled check warns 168 hours before SCIM token expiry, once per token per expiry value, from a stored alert record.

## Structure

The rules stay in `internal/store/groupclaims`. `groupclaims.Tx` gets one read of the closed switch of a group, and each dialect (`internal/store/sqlite/group_claims.go`, `internal/store/postgres/group_claims.go`) supplies its query. No new port: the conformance suite `RunGroupClaims` checks both dialects.

## Risks

- Adapters that bypass the one function bring back divergent behavior.
- WARN lines are not a durable channel.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The applier checks closed first, then protected, before any write. | Add to a protected group, to a closed group and to a group whose protected check fails; each is in Refused with no row. |
| service | The service refuses in the write transaction and audits in the same transaction. | Remove the port check and show the service still refuses; fail the audit write and show 500 and no row. |
| HTTP handler | The handler maps refusal to a SCIM error or to skip-with-sign-in, and declares server:manage-sign-in plus a fresh check. | Call each configuration route without a fresh step and show 403; send a SCIM add to a protected group and show the SCIM error. |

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
| Expired-token audit volume | 1 | audit entry per token per expiry value | one installation, any number of uses |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
 subgraph External[Identity provider]
 IDP[SCIM client or claim source]
 end
 subgraph Server[OpenDustpan server]
 H[HTTP handler]
 S[Service]
 P[pkg/principal function]
 end
 subgraph Data[Database]
 DB[(memberships and audit)]
 end
 IDP --> H --> S --> P --> DB
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Identity provider to server | E | The identity provider adds itself or a person to a protected group. | boundary check | The constructor accepts only the sources scim, claim and ldap and a non-empty provider or token ID. | Call the function with an unknown source and an empty ID and show a refusal with no row. |
| Identity provider to server | E | The identity provider adds itself or a person to a protected group. | encode or contain | Group IDs are bound as SQL placeholders and checked to belong to the home of the principal. | Send a group ID of another home and a quote-laden ID and show no row. |
| Identity provider to server | E | The identity provider adds itself or a person to a protected group. | limit | One request holds at most 100 group values. | Send 101 values and show a refusal with no row. |
| Identity provider to server | E | The identity provider adds itself or a person to a protected group. | authorize at point of use | The function refuses protected and closed groups in the write transaction. | Add to a protected group and to a closed group and show no row. |
| Identity provider to server | E | The identity provider adds itself or a person to a protected group. | fail closed | An audit failure ends the change. | Fail the audit write and show 500 and no row. |
| Identity provider to server | R | A refused or accepted change leaves no record. | boundary check | The constructor requires a source and a provider or token ID for each audit entry. | Build a change with no source and show a refusal. |
| Identity provider to server | R | A refused or accepted change leaves no record. | encode or contain | Audit fields are bound as placeholders and CR and LF are removed from log text. | Use a group name with CR and LF and show a clean WARN line. |
| Identity provider to server | R | A refused or accepted change leaves no record. | limit | One audit entry per change, with a size limit on its fields. | Send a 1 MB group name and show a refusal. |
| Identity provider to server | R | A refused or accepted change leaves no record. | authorize at point of use | The audit write runs under the same checked change in the transaction. | Write the audit entry for a refused group and show it names the rule. |
| Identity provider to server | R | A refused or accepted change leaves no record. | fail closed | The audit entry shares the transaction with the membership. | Fail the audit write and show no membership. |
| Identity provider to server | D | A client floods expired-token uses to fill the audit log. | boundary check | The token ID and expiry value are read from the stored token, not from the request. | Send a forged expiry value and show the stored value in the entry. |
| Identity provider to server | D | A client floods expired-token uses to fill the audit log. | encode or contain | The alert record key is the token ID plus expiry value, bound as placeholders. | Use a token ID with SQL text and show one record under the exact key. |
| Identity provider to server | D | A client floods expired-token uses to fill the audit log. | limit | One audit entry per token per expiry value. | Replay 1000 uses and count one entry. |
| Identity provider to server | D | A client floods expired-token uses to fill the audit log. | authorize at point of use | The refusal of an expired token happens before any write other than the one alert record. | Use an expired token and show no membership or configuration change. |
| Identity provider to server | D | A client floods expired-token uses to fill the audit log. | fail closed | An expired token is refused when the alert record write fails. | Fail the record write and show the use is still refused. |
| Administrator to server | S | A caller with no fresh step changes the provider configuration. | boundary check | The route needs server:manage-sign-in and a fresh step inside the one window. | Call each route with an aged step and show 403. |
| Administrator to server | S | A caller with no fresh step changes the provider configuration. | encode or contain | The handler decodes the body strictly and rejects unknown fields. | Send an unknown field and show 400 with no change. |
| Administrator to server | S | A caller with no fresh step changes the provider configuration. | limit | The body has a size limit. | Send an oversized body and show 413 with no change. |
| Administrator to server | S | A caller with no fresh step changes the provider configuration. | authorize at point of use | The service checks the action on the installation again before the write. | Call the service with a caller without the action and show a refusal. |
| Administrator to server | S | A caller with no fresh step changes the provider configuration. | fail closed | An error in the fresh check denies the change and writes an audit entry. | Make the fresh check fail and show 403 with an audit entry. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Refused SCIM add | Audit write fails. | Return 500 with no SCIM refusal body. | No state change. |
| Refused group claim | Audit write fails. | Block the sign-in with 500. | No state change. |
| SCIM token expiry alert | Scheduler restarts before the 168-hour check. | Recompute from the stored expiry and the stored alert record. | One alert per expiry value. |
