## Context

Trust and full sync both feed one membership function.

## Decisions

1. **Trust as its own port.** `principal.GroupTrustStore` keeps the trust, and `principal.Group` has no trust field, so a create or an update of a group cannot set or clear it. `principal.GroupTrust` has unexported fields. Only `NewGroupTrust` makes a trusted value, and it needs a setter and a time. The service refuses a change when it has no reach port or no fresh step guard. The store runs the reach check of `access.Service.GroupTrustCheck` in the write transaction, before the write. Changes of one group serialize, and the last commit wins. A sync reads the trust in its write transaction.
2. **Full sync as setting input.** The setting is `principal.fullSync`. The membership function reads it in its write transaction, which takes the same lock as a change of the setting. The handler of the settings resource lets only a site administrator change it, because full sync covers the group of the site administrators. Provisional decision: the API is the only layer that sets it, until the owner confirms the open question.
3. **Fresh step by method.** The fresh step guard (`freshstep.Guard`) decides the step. SSO methods use their protocol parameter. OAuth and trusted header use a factor of OpenDustpan. Owner decision, 13 Nov 2026 (queue P21): a write-access group is protected by default. Trust still overrides protection for one group, with the same checks.

## Structure

The port `GroupTrustStore` and the type `GroupTrust` with a constructor. Stored references use stable IDs. No new tool. Schema edits go in place in the baseline.

## Risks

- A trusted group widens access.
- Full sync makes each removal final.
- Baseline edits need a dev reset on a dev installation.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler | Checks the action, the fresh step and the input. | Calls with no fresh step, no factor, an agent token, no action and bad IDs get 403, 404 or 400. |
| service | Checks reach and fresh authentication. | Stale step and uncovered reach are refused. |
| port adapter | Write in one transaction on the group row. | Two parallel writes leave one stored value. |

## Diagrams

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/principal]
P2[internal/api/server]
P3[pkg/principal/principaltest]
P2 --> P1
P3 --> P1
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Latency of a trust change | 500 | ms at the 99th percentile | PUT and DELETE /api/server/groups/{id}/trust on one server process |
| Audit completeness | 100 | percent of trust and full sync changes with an audit entry | one installation |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
 subgraph Caller[Caller boundary]
 A[Site administrator client]
 end
 subgraph Server[Server boundary]
 H[HTTP handler] --> S[Group trust service]
 S --> M[Membership function]
 end
 subgraph Store[Store boundary]
 D[(SQL store)]
 end
 subgraph IdP[Identity provider boundary]
 P[Group claims]
 end
 A --> H
 S --> D
 P --> M
 M --> D
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Caller boundary | E | A caller without reach or a fresh step sets trust and widens access. | boundary check | The handler refuses each body: the method and the path say all of the change. | A bad ID and a body give 404 and 400. |
| Caller boundary | E | A caller without reach or a fresh step sets trust and widens access. | encode or contain | The store uses placeholders only for the group ID. | A group ID with SQL text changes no row and gives 404. |
| Caller boundary | E | A caller without reach or a fresh step sets trust and widens access. | limit | The handler reads at most one byte of a body. | A body of one space gives 400 and changes nothing. |
| Caller boundary | E | A caller without reach or a fresh step sets trust and widens access. | authorize at point of use | The service checks server:manage-sign-in and reach cover for the group. | An uncovered caller and a caller without the action get 403. |
| Caller boundary | E | A caller without reach or a fresh step sets trust and widens access. | fail closed | While `freshAuthEnabled` is on, a stale step, no factor, an agent token or IdP-started SAML is refused and audited. | Each of these gets 403 mfa.fresh-step-required. |
| Identity provider boundary | T | The identity provider adds members to a protected group that is not trusted. | boundary check | The membership function accepts only group values that the mapping names. | An unmapped group value adds no membership. |
| Identity provider boundary | T | The identity provider adds members to a protected group that is not trusted. | encode or contain | Memberships reference the group by stable ID, not by name. | A group renamed to a trusted name gets no trust. |
| Identity provider boundary | T | The identity provider adds members to a protected group that is not trusted. | limit | A closed group and a break-glass account stay unchanged. | A sync over a closed group and a break-glass member changes nothing. |
| Identity provider boundary | T | The identity provider adds members to a protected group that is not trusted. | authorize at point of use | The membership function refuses the add unless the group is trusted or full sync is on. | An add to an untrusted protected group is refused and audited. |
| Identity provider boundary | T | The identity provider adds members to a protected group that is not trusted. | fail closed | A trust row that is not valid counts as no trust. A store read error fails the sync. | A row with no setter gives no trust. A read error adds no membership. |
| Store boundary | R | A trust change has no record of who made it. | boundary check | The adapter rejects a trust row with no setter or time. | A write with an empty setter fails. |
| Store boundary | R | A trust change has no record of who made it. | encode or contain | The audit entry is built from typed fields. `NewGroupTrust` refuses a setter with a hidden character. | A setter with CR and LF gives no trust. |
| Store boundary | R | A trust change has no record of who made it. | limit | The write touches only the group row in one transaction. | A trust write changes no other group row. |
| Store boundary | R | A trust change has no record of who made it. | authorize at point of use | The adapter takes only a value that the constructor made. | A raw bool cannot compile as a trust value. |
| Store boundary | R | A trust change has no record of who made it. | fail closed | The audit entry is written in the same transaction as the change. | A failed audit write rolls back the trust change. |
