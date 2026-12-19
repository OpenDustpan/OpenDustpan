---
rfc: 146
title: The stored form of a notification filter, and where name patterns fit
status: accepted
created: 2026-12-18
adr: 424
---

# RFC 146. The stored form of a notification filter, and where name patterns fit

Status: accepted. The owner accepted option B on 2026-12-18. ADR 424 records the decision. Issue #2991.

## The rule that this RFC applies

[ADR 391](../adr/0391-a-stored-reference-to-an-entity-is-its-stable-id.md) decision 2 (owner, 2026-11-20):

> Each stored reference to an entity uses the stable ID of the entity. [...] A name is a label for people. The store may keep a name next to the ID for display. A name never decides a match, a grant or a rule.

[ADR 362](../adr/0362-owner-decisions-of-8-november-2026-stable-ids-store-order-mysql-baseline-hashes-and-portable-backups.md) decision 1 (owner, 2026-11-08) says the same. Both ADRs leave the form open. ADR 362 "Not decided here": "The form of the migration from names to IDs in each ADR and each code path [...] A new ADR or an RFC must decide it, because it can change a stored shape." ADR 391 "Not decided here": the other stored references by name "Each needs its own ADR or RFC". This RFC is that RFC for the notification filter.

The owner comment on #2991 (2026-12-18) names the tension that this RFC must face: "a pattern such as `opentofu:shop/*` matches by name, which ADR 391 decision 2 forbids for entities."

Related: [RFC 133](0133-the-form-of-the-move-from-names-to-ids-in-limits-and-gates.md) (limits and gates) and [RFC 136](0136-stored-references-to-stable-ids-for-views-profiles-and-approvers.md) (saved views, profiles, approvers). This RFC uses the edge form of RFC 136 ("The form that all three items share") where it fits, so that a reader learns one form.

## What is already on main, and what is not

The issue has two parts: the scope of a notification row, and the filter of a subscription. Only the second part is open.

**The scope is the namespace ID today.** A reading of `origin/main` (`2549019`) shows:

- `notify.Scope` holds the namespace ID and the name as a label. Its doc says: "The ID decides which rows a namespace reaches. A name is never a key" (`pkg/notify/scope.go:12-23`).
- Both SQL adapters write and read every notification table by `Scope.ID()`: subscriptions (`internal/store/sqlite/notifications.go:858` and `:939`, `internal/store/postgres/notifications.go:881` and `:956`), sinks and sink secrets (`internal/store/sqlite/sinks.go:63-258`, `internal/store/postgres/sinks.go:64-272`), and the outbox (`internal/store/notifystore/notifystore.go:91`).
- `notify.Route` refuses a subscription of another scope ID, with a denial entry (`pkg/notify/route.go:767-805`).
- `notify.Reader.CanRead` reads the namespace by its name, and then refuses the read when the live ID is not the ID of the notification (`pkg/dustpan/notify_reader.go`, `liveNamespace`, reason `reasonScopeIDMismatch`). This answers the "Not verified" point of the issue: a namespace that someone deletes and makes again under the same name does not read the notifications of the old namespace.

So a new namespace with an old name does not get the sinks, the subscriptions or the notifications of the old one. No code change is necessary for the scope. The parent task asked for a separate pull request for this part. There is no such pull request, because the work is on main.

**The filter is still by name.** `notify.Filter.Objects` is a list of text entries (`pkg/notify/route.go:527-536`). An entry is a unit reference such as `opentofu:shop/network`, or a prefix that ends in `/*` such as `opentofu:shop/*`. `Filter.Match` compares each entry with `Notification.Object`, the text reference of the object (`pkg/notify/route.go:554-581`). The store keeps the list as JSON text in `notification_subscriptions.objects` (`internal/store/sqlite/migrations/0168_baseline.sql:1621-1632`, and the same table in the PostgreSQL baseline). `Filter.Validate` checks only the count of entries (at most 50). It does not parse an object entry.

The settings notices also use a name in the object: `NotificationsObject` gives `notifications:<namespace name>` (`pkg/notify/route.go:650-658`). A subscription can name that object in its filter.

## Problem

A user can rename a unit, and can delete a unit and make it again with the same name. An exact entry of a filter follows the name, not the unit.

| Event | What a filter entry `opentofu:shop/network` does today |
| --- | --- |
| The workspace `network` is renamed to `core-network` | the subscription stops sending its notifications, with no message |
| The workspace `network` is deleted and a new `network` is made | the subscription sends the notifications of the new workspace |
| A collection is renamed | an entry cannot name a collection today, so no effect |

The second row is the failure that ADR 362 decision 1 names. The first row is a silent stop, and "No magic" in `CLAUDE.md` forbids a silent change.

The namespace part of an entry is also a name. Because the scope is the namespace ID, a namespace part that differs from the name of the scope can never match: such an entry is dead. A namespace cannot be renamed today (no rename route under `internal/api`), so the namespace part does not drift. But it is a name in a stored rule, and the form must say what happens to it.

A pattern is different from an exact entry. `opentofu:shop/*` names no single entity. It is a rule over names: "each OpenTofu unit of this namespace". `pulumi:acme/web/*` is "each stack of the Pulumi project `web`". ADR 391 decision 2 says "A name never decides a match, a grant or a rule". Read word for word, a name pattern is a rule that a name decides. So a pattern cannot stay as it is without an explicit word of the owner.

## What a pattern gives

The options depend on what a pattern selects that an ID cannot.

1. **All units of one tool in the namespace** (`opentofu:shop/*`). The namespace part is the scope. So the pattern is a selector by tool. A tool is not an entity that a user can rename. A field `tools: ["opentofu"]` gives the same result with no name.
2. **All stacks of one Pulumi project** (`pulumi:acme/web/*`). A Pulumi project is a part of the stack name. Is the project an entity with a stable ID in OpenDustpan? This RFC did not find one. A selector by project is a match by a name part.
3. **All units of a collection.** An entry cannot name a collection today. A collection has a stable ID (ADR 391 decision 1 names collections). A collection entry by ID is a reference to an entity, and the rule allows it.
4. **All units whose name has a prefix**, for example `web-*`. `matchList` does not support this today: the wildcard is `/*` only, at a slash.

So the only pattern that has no ID form is the Pulumi project prefix, and a future name prefix.

## Options

Each option keeps the scope by namespace ID, the type entries (`job.*` is a type, not an entity) and `minSeverity` as they are.

### Option A. IDs for exact entries, and a separate field for name patterns, with an explicit exemption

- **Stored:** `objects` becomes a list of entries `{id, reference}`: the stable ID of a unit or a collection, and the reference at the save, for display only. A new field `patterns` holds the name patterns as text, for example `opentofu:*` or `pulumi:web/*`, with no namespace part.
- **At the edge:** the form of RFC 136. A request names a unit by its reference or by its ID. The service resolves the reference once, in the namespace of the subscription, and stores the ID. An unknown reference is an error, and nothing is stored.
- **At the match:** an entry matches when `Notification.ObjectID` is its ID, or (for a collection) when the unit is in the collection. A pattern matches the text reference, as today.
- **Tension:** a pattern is a rule that a name decides. This option needs the owner to write an exemption: "A filter pattern is not a stored reference to an entity. It selects by name on purpose, and the API shows it as a pattern." The exemption changes ADR 391 decision 2 and ADR 362 decision 1 in a narrow way. A recreated unit matches a pattern that the old unit matched. A person who wants to avoid that uses an exact entry.
- **Gives:** every selection of today keeps working. The issue text expects this form ("A pattern stays a pattern, in its own field").
- **Costs:** two fields. An exemption to an owner rule, which other features can then cite. A pattern still follows a deleted-and-recreated name.

### Option B. IDs only, with a tool selector and collection entries, and no name patterns

- **Stored:** `objects` becomes a list of entries `{kind, id, reference}`, where `kind` is `unit` or `collection`. A new field `tools` holds tool codes (`pulumi`, `opentofu`). No field holds a name pattern.
- **At the edge:** the form of RFC 136, as in option A. A request that sends a text that ends in `/*` gets `400` with the text "a filter entry names one unit or one collection. To select each unit of a tool, use tools". The settings object `notifications:<namespace>` becomes the entry kind `settings`, with no name: the scope already names the namespace.
- **At the match:** by `Notification.ObjectID` for a unit, by the collections of the unit for a collection, and by the tool of the unit for `tools`. No text compare.
- **Tension:** none with ADR 391 decision 2. No name decides a match.
- **Gives:** rename keeps the subscription. A recreated unit or collection does not match. Selection 1 ("all units of one tool") keeps working through `tools`. Selection 3 (collections) is new.
- **Costs:** the Pulumi project prefix (selection 2) goes away. A team that wants "each stack of project `web`" makes a collection and names it. A notification must carry the stable unit ID in `ObjectID` and enough to find the collections and the tool of the unit. ADR 145 decision 14 changes: its example `opentofu:shop/*` goes.

### Option C. Keep the text entries, and add an ID check at use

- **Stored:** each exact entry holds the reference and the ID that the unit had at the save (option 3 of RFC 133, option D of RFC 136). Patterns stay text in the same list.
- **At the match:** an exact entry matches only when both the reference and the ID agree. A recreated unit does not match. A renamed unit does not match either, and the subscription shows the entry as stale.
- **Tension:** a pattern still matches by name, with no exemption written. This keeps the conflict with ADR 391 decision 2 open.
- **Gives:** the smallest change to the wire shape.
- **Costs:** two fields for one reference. A rename still stops the subscription, now with a visible stale state instead of silence. The conflict for patterns stays.

### Option D. Do nothing

The filter keeps names. A recreated unit gets the subscriptions of the old one. This conflicts with the owner decision (ADR 362 decision 1, ADR 391 decision 2), so it is listed only for completeness.

## Comparison

| | A | B | C | D |
| --- | --- | --- | --- | --- |
| A rename keeps the subscription | yes | yes | no (stale) | no (silent) |
| A recreated unit does not match an exact entry | yes | yes | yes | no |
| A recreated unit does not match a pattern | no | no pattern | no | no |
| Needs an exemption to ADR 391 decision 2 | yes | no | yes, not written | conflicts |
| Pulumi project prefix | kept | gone (use a collection) | kept | kept |
| Collection entries | yes | yes | no | no |
| Wire change of the subscription API | yes | yes | small | none |

## Recommendation

Recommendation only. The owner decides.

**Option B.** It applies the owner rule with no exemption, and an exemption is the precedent that the rule exists to prevent. The selection that most teams use, "each unit of a tool", stays as `tools`, and a tool is not a renamable entity. Collections give a stable group for the rest, and they get a filter entry that they do not have today. The one loss is the Pulumi project prefix. A collection replaces it, and a collection has a stable ID.

If the owner wants name patterns, option A is the fallback. The exemption then must be narrow: a pattern in a notification filter only, shown in the API as `patterns`, never in a grant or a gate.

## Upgrade path

No tag shipped a subscription (`git tag` is empty on 2026-12-18), so no stored shape needs a conversion (ADR 72; ADR 322, "No migrations or compatibility code before the first tag"). Under option A or B:

- Both dialect baselines change in place: `notification_subscriptions.objects` holds the new JSON entries, and a new column holds `tools` (option B) or `patterns` (option A). No numbered migration. A dev installation runs `opendustpan dev reset` (ADR 324).
- The store codec (`internal/store/notifystore`) refuses a stored entry with no ID, or with an ID that does not have the grammar of a unit or a collection ID (`ErrCorrupt`), because a backup, a restore or another version can write the row.
- The subscription routes are a tool-neutral API. They can break before 1.0 (ADR 73). The console change merges before the next server tag.
- A restored backup that names a unit which the installation does not have shows that entry as `missing` and matches nothing.

## Hostile cases, for any option that stores IDs

Each case needs one test for each layer: the HTTP handler, the service, the store codec and `Filter.Match` (ADR 250).

| # | Case | Expected |
| --- | --- | --- |
| 1 | Delete a unit and make it again with the same name | the old exact entry matches nothing |
| 2 | Rename a unit | the entry still matches, and shows the new name |
| 3 | A request sends a unit ID that no unit has | refused at the edge; nothing stored |
| 4 | A request sends the ID of a unit of another namespace | `404`, with no name, ID or count of the other namespace (ADR 220 decision 11) |
| 5 | A request sends both a reference and an ID, or neither | refused |
| 6 | A stored row holds an entry with no ID, or an ID with a hidden character | `ErrCorrupt`; fail closed |
| 7 | A notification has an empty `ObjectID` | no exact entry matches it |
| 8 | Option B: a request sends a text that ends in `/*` | refused, with the text that names `tools` |

## ADR check

Searched with `docs/adr/INDEX.md`, then `rg` over `docs/adr` and `docs/rfc` for "filter", "subscription", "stable ID" and "by name".

| ADR | Decision line | Chain (from `INDEX.md`) | Effect |
| --- | --- | --- | --- |
| [362](../adr/0362-owner-decisions-of-8-november-2026-stable-ids-store-order-mysql-baseline-hashes-and-portable-backups.md) decision 1 (owner) | "Every stored reference to an entity uses the stable ID of the entity [...] A name is a label for people only." | ADR 363 extends decision 2 only. | The rule. Options A and C need an exemption for patterns, which changes this decision in a narrow way. Option B changes nothing. |
| [391](../adr/0391-a-stored-reference-to-an-entity-is-its-stable-id.md) decision 2 (owner) | "A name never decides a match, a grant or a rule." | ADR 393 supersedes decisions 1 and 3; decision 2 stays. | Option A needs a written exemption here. Option C keeps a conflict. Option B changes nothing. |
| [145](../adr/0145-one-event-model-and-sinks.md) decision 14 | "A filter selects by type (`job.failed` or `job.*`), by object (a unit reference or `opentofu:shop/*`), and by a minimum severity." | ADR 146, 149, 197, 203, 204, 210, 234, 241, 248, 262, 315, 334 change or extend other decisions. Decision 14 is not changed. | A, B and C change the words "a unit reference or `opentofu:shop/*`". B also adds collections and tools. |
| [72](../adr/0072-scale-out-on-one-database.md), [322](../adr/0322-no-migrations-or-compatibility-code-before-the-first-tag.md), [324](../adr/0324-a-schema-mismatch-refuses-and-dev-reset-starts-again.md) | No conversion before the first tag; `dev reset` for a mismatch | Not changed. | The baselines change in place. |
| [73](../adr/0073-breaking-changes-before-1-0.md) | The tool-neutral APIs may break before 1.0 | Not changed. | The subscription routes change their shape. |
| [220](../adr/0220-isolation-between-namespaces-on-shared-infrastructure.md) decision 11 (owner) | "An ID of another namespace answers 404" | Not changed. | Hostile case 4. |
| [250](../adr/0250-defense-in-depth-for-security-code.md) (owner) | One test for each layer of security code | Not changed. | A filter decides what leaves the server, so it is security code. |

No option of this RFC conflicts with an owner-tagged decision without asking the owner for it in writing. Options A and C ask for an exemption. Option B asks for nothing.

## Open questions

1. **Option A, B or C.** The owner decides. Recommendation: B.
2. **The Pulumi project prefix under option B.** Is it acceptable that a team uses a collection in its place? If no, option A with a narrow exemption.
3. **The settings object.** `notifications:<namespace name>` is a name in the object text. Under option B it becomes the entry kind `settings`. Does the owner want the same change to `Notification.Object` for the settings notices, or only in the filter?
4. **What a unit notification carries.** Options A and B need the stable unit ID in `Notification.ObjectID`, and the collections and tool of the unit at route time. Does the producer write them into the notification, or does the dispatcher read them at route time? Recommendation: the producer writes the unit ID and the tool, and the dispatcher reads the collections at route time, so that a move between collections is seen.
5. **The namespace part of an entry today.** Before the form lands, a save can refuse an entry whose namespace part is not the namespace of the subscription. That needs no new stored shape, but the chosen option replaces the entry form. Recommendation: no interim check; land the chosen form.

## Checklist

- [x] Tolerates asynchronous replication between installations: a subscription save stays one write of one namespace, under its fence, with its audit entry in the same transaction. The lookup of a unit or a collection is a read before the write. No write waits for another installation (ADR 248 decisions 3, 6 and 9).

## Outcome

Accepted on 2026-12-18: option B. [ADR 424](../adr/0424-a-notification-filter-stores-stable-ids-and-a-tools-selector.md) records the decision of the owner. Open questions 3 and 4 stay with the change that builds the stored form, within the limits of ADR 424.
