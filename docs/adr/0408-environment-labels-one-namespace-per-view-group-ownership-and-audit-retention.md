# 408. Environment labels, one namespace for each view, group ownership and audit retention

Status: accepted · 2026-12-05. Records the decisions of the project owner of 5 December 2026 on RFC 4 and RFC 22

Changed by:

- ADR 409 changes decision 2: the access-review export is a second named exception. Background work is not a view.

Changes:

- Extends ADR 51 decision 7: an environment is a label with a reserved key. It grants no access.
- Extends ADR 52 decision 2: a group owns units through an ownership grant, and a group has owners through an ownership grant.
- Extends ADR 68 decision 2: a deletion by retention writes a signed anchor entry with the hash of the last deleted entry.

## Context

[RFC 4](../rfc/0004-what-sits-under-a-namespace.md) keeps three questions open:

- "Is environment a concept of its own, or only a tag?"
- "Do teams own units directly, or through a group?"
- "Can a view span namespaces? Two namespaces can have two primary installations, so such a view touches data residency."

ADR 51 lists "the environment as a concept, views across namespaces" as open ideas of RFC 4.

[RFC 22](../rfc/0022-audit-log.md) asks: "Retention: how long the server keeps entries, and how a delete of old entries keeps the chain check valid". ADR 68 decision 2 says: "A later ADR decides how, for example with a retention anchor (RFC 22)."

The project owner answered these questions on 5 December 2026. Two answers differ from the recommendation of the PM: Q4-2 and Q4-3. On Q4-2 the owner wrote: "We don't support using DB semantics for cross namespace calls. Generally the rule is no one, except probably the carve out for remote reads." On Q4-3 the owner wrote: "Both. Groups might, e.g. be owned by a platform team and units by other teams."

No tag shipped these features, so the project needs no migration and no compatibility path (ADR 72).

## Decision

1. **An environment is a label with a reserved key (owner, 2026-12-05).** Q4-1. The owner's word is "tag". The glossary term is label. An environment such as `dev`, `staging` or `prod` is the value of a label with a reserved key. It is not an object of its own. The promotion paths of RFC 55 give the order of the environments. A label never grants access (ADR 51 decision 7).
2. **No view reads more than one namespace (owner, 2026-12-05).** Q4-2. This differs from the recommendation of the PM.
   - No view reads more than one namespace, for any principal. This includes an operator and a principal with a grant on the installation.
   - The server uses no database query across namespaces to answer a view.
   - The one exception is the remote read of outputs: a read of the outputs of a unit in another namespace through an output-sharing rule. It has its own grant check (ADR 273, ADR 393).
   - A person who works in two namespaces opens one view for each namespace.
3. **A group owns units through an ownership grant (owner, 2026-12-05).** Q4-3. This differs from the recommendation of the PM: it adds the owners of a group (decision 4).
   - The owner of a unit is a group. A team is a group (ADR 52 decision 2).
   - The ownership is an ownership grant: a stored grant with the group as the holder and the unit as the object.
   - The grant has a creator and a time. A person can list it, audit it and revoke it, as each grant.
4. **A group has owners through an ownership grant (owner, 2026-12-05).** Q4-3.
   - A group has owners: an owning team or another group.
   - The ownership of a group is a stored grant too: the owning group is the holder, and the owned group is the object.
   - The owners of a group and the owners of its units can be different. For example, a platform team owns a group, and other teams own units.
5. **Keep the audit log forever by default, with a signed anchor (owner, 2026-12-05).** Q22-1.
   - The server keeps each audit entry forever by default (ADR 68 decision 1).
   - An operator can set a retention period (ADR 68 decision 2).
   - Each deletion by retention writes a signed anchor entry. The anchor holds the hash of the last deleted entry.
   - The chain check starts from the anchor, so it stays valid after the deletion.

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- Spacelift and env0 use labels for an environment (decision 1).
- GitHub enterprise views stay with the enterprise owner (decision 2).
- GitHub CODEOWNERS names teams, and a team is a group (decisions 3 and 4).
- PCI DSS v4.0.1 requirement 10.5.1 asks for at least 12 months of audit history. AWS CloudTrail Lake lets the operator set the retention period (decision 5).

## Consequences

- The glossary gets the reserved label key of an environment and the term ownership grant.
- Every view and every list route answers from one namespace. The OpenSpec changes and the docs that assume a view across namespaces change, after the owner decides the open conflicts below.
- The audit log gets an anchor entry kind. The chain check of ADR 60 and ADR 64 reads it.

## Open conflicts

Decision 2 conflicts with these ADRs. They are not amended here. The owner decides each one:

- ADR 52 decision 8: "A principal with the right grant on the installation sees and manages every namespace in one view."
- ADR 210 decision 4: "Reads across namespaces use the wildcard `-`. ... `GET /api/dustpan/v1/namespaces/-/units` lists every unit that the caller can read, in each namespace."
- ADR 216 decision 10 (owner): "A read with `namespaces/-` (ADR 210 decision 4) answers only the namespaces in which the caller has a grant".
- ADR 220 decision 3 sets `dustpan.namespace_ids` for `namespaces/-` to "the namespaces where the caller has a grant".
- ADR 247 uses `GET /api/dustpan/v1/namespaces/-/units` for the entity tab of a Backstage component.
- ADR 162 decision 13: "An edge can link units of two namespaces. A walk follows it when the caller can read both units."
- ADR 163 decision 9: "Across namespaces, only with a link." The classification of unmanaged resources reads the units of two linked namespaces.
- ADR 216 decision 8 (owner): "A join across namespaces needs both namespaces." Its joins include a namespace link and a dependency edge across namespaces. They are not only output-sharing rules.
- RFC 55 decision 1: a comparison of two units across two namespaces.

Decisions 3 and 4 conflict with these ADRs. They are not amended here:

- ADR 160 decision 3 makes an owner `group:<name>`, `principal:<ID>` or other text. There, an owner is a context field, not a grant.
- ADR 225 resolves `unitOwners` "only from the context layers (ADR 160". Decision 3 makes the owner of a unit an ownership grant.

## Not decided here

- The reserved key of the environment label, and who can set it.
- The role of an ownership grant, and the actions that it holds, if any.
- Whether a unit or a group can have more than one owner.
- Whether a principal, not only a group, can hold an ownership grant.
- The key that signs a retention anchor when the signed checkpoints of ADR 60 decision 18 are off.
- Operator work across namespaces that is not a view, for example a backup, a restore, a migration or the retention deletion (ADR 220).

## Changelog

- 2026-12-05, amendment (ADR 409), with the owner's word of 2026-12-05:
  decision 2 says "The one exception is the remote read of outputs".
  The words stay. The access-review export is a second named exception,
  and background work is not a view. Read ADR 409 decisions 2 and 4.
