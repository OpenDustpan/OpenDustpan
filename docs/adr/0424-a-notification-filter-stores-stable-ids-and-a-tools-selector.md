# 424. A notification filter stores stable IDs and a tools selector, and no name patterns

Status: accepted · 2026-12-18. Records the decision of the project owner of 18 December 2026. Accepts option B of RFC 146

Changes:

- Changes ADR 145 decision 14: a filter selects an object by the stable ID of a unit or a collection, and by tool. The entry `opentofu:shop/*` and every other name pattern go.
- Extends ADR 362 decision 1: the rule applies to the object entries of a notification filter.
- Extends ADR 391 decision 2: a notification filter is a rule, so no name decides its match. The filter needs no exemption.

## Context

ADR 145 decision 14 lets a subscription filter select by object: "a unit reference or `opentofu:shop/*`". The store keeps each object entry as text, and the match compares the text with the reference of the notification. A rename of a unit stops the subscription with no message. A unit that someone deletes and makes again with the same name gets the subscriptions of the old unit.

ADR 362 decision 1 and ADR 391 decision 2 (owner) say that each stored reference to an entity uses its stable ID. ADR 391 decision 2 also says: "A name never decides a match, a grant or a rule". Both ADRs leave the stored form open. [RFC 146](../rfc/0146-the-stored-form-of-a-notification-filter.md) gave four options for the stored form of the filter. A name pattern such as `opentofu:shop/*` is a rule that a name decides. So option A and option C needed an exemption to ADR 391 decision 2. Option B needed none.

The owner, on issue #2991, 18 December 2026:

```text
"RFC 146 option B is accepted. A notification filter stores only stable
IDs for its unit and collection entries, plus a tools selector, and no
name patterns, so ADR 391 decision 2 needs no exemption."
```

## Decision

1. **Stable IDs only (owner, 2026-12-18).** An object entry of a notification filter names one unit or one collection by its stable ID. The store may keep the reference of the entity next to the ID, for display only. A rename keeps the match. A unit or a collection that someone deletes and makes again has a new ID, and the old entry does not match it.
2. **A tools selector (owner, 2026-12-18).** A filter has a list of tools, for example `pulumi` and `opentofu`. A notification of a unit matches when the tool of the unit is in the list. This replaces the pattern "each unit of one tool in the namespace". A tool is not an entity that a user can rename.
3. **No name patterns (owner, 2026-12-18).** A filter stores no name pattern and no name prefix. The server refuses a request that sends an object entry that ends in `/*`. The Pulumi project prefix (`pulumi:acme/web/*`) goes. A team that wants a group of stacks makes a collection and names the collection in the filter.
4. **No exemption (owner, 2026-12-18).** ADR 391 decision 2 applies to the notification filter with no exemption. No name decides a match of a filter.

## Consequences

- The scope of a subscription stays the namespace ID. The type entries (`job.*` is a type, not an entity) and the minimum severity stay as ADR 145 decision 14 says.
- A notification of a unit must carry the stable ID of the unit and its tool, so that the match needs no name.
- No tag shipped a subscription, so both baselines change in place, with no conversion (ADR 72, ADR 322).
- The subscription routes are a tool-neutral API. Their shape changes before 1.0 (ADR 73).

## Not decided here

- Whether the settings notices change `Notification.Object` too, or only the filter entry for the settings object (RFC 146 open question 3).
- Whether the producer or the dispatcher reads the collections of a unit (RFC 146 open question 4). The build change chooses within the limits of this ADR.
