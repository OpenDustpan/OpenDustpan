---
version: 1
---

Issue: #2991.

## Why

**Persona: namespace administrator.** A namespace administrator subscribes a destination to the notifications of one workspace. Later a person renames the workspace, or deletes it and makes a new workspace with the same name.

Today the filter of a subscription stores each object entry as text: a unit reference such as `opentofu:shop/network`, or a prefix such as `opentofu:shop/*` (`pkg/notify/route.go`, `Filter.Objects []string`; the column `notification_subscriptions.objects` in both baselines). The match compares the text with the reference of the notification. So:

1. A rename stops the subscription, with no message.
2. A workspace made again with the old name gets the notifications of the subscription of the old workspace.

ADR 424 (owner, 2026-12-18) decides the stored form: stable IDs for unit and collection entries, a tools selector, and no name patterns.

User path:

- API: `POST /api/dustpan/v1/namespaces/{namespace}/subscriptions` with `filter.objects` entries `{"kind":"unit","id":"ws-..."}`, `{"kind":"collection","id":"col-..."}` or `{"kind":"settings"}`, and `filter.tools`. The person reads the unit ID from the inventory API (`unitID`) and the collection ID from the collection answers (`id`).
- Errors: a text entry or a pattern answers 400 `sink.subscription-invalid`, and the text names `filter.tools`. An ID that the namespace does not hold answers 404 `sink.subscription-object-not-found`; the one command that helps is the unit list of the inventory API.
- Docs: `docs/reference/notification-destinations-api.md`.
- Console: the console reads the same API. Its change is in the console repository, before the next server tag (the tool-neutral API can break before 1.0).

## What Changes

- `pkg/notify`: `Filter` gets `Objects []ObjectEntry` and `Tools []string`. `ObjectEntry` has unexported fields, and only `NewObjectEntry` makes one, so an entry with a name, a reference or a pattern cannot exist. `Filter.Match` takes the unit of the notification (`FilterUnit`) as the router read it, and matches by stable ID, by collection ID and by tool only.
- `pkg/notify`: the new port `FilterObjects` (`FilterUnit`, `FilterReference`) with the suite `notifytest.RunFilterObjects`. Both SQL stores implement it and run the suite.
- `notify.Route` reads the unit of a notification once, through the port, when a filter needs it.
- `subscriptionsvc`: a create and a replace read each ID in the namespace of the subscription and store the reference of the store as a label. A read shows the current reference, and marks an entry of a deleted unit or collection `missing`.
- HTTP: the filter wire shape changes. A refusal of an ID that the namespace does not hold writes a denial entry.
- Store: the column `objects` holds JSON entries `{kind, id, reference}`, and the new column `tools` holds the tools, in the baseline of each dialect. The codec refuses a stored entry with no ID, with a name, or with an unknown kind or tool (`ErrCorrupt`). The backup holds the new column.
- `pkg/dustpan`: the option `WithFilterObjects`. The default is the sink store when it implements the port.

Upgrade path: none. No tag shipped a subscription (`git ls-remote --tags origin` lists no tag on 2026-12-18), so the baselines change in place (ADR 72, ADR 322).

## ADR check

- **ADR 424 decisions 1 to 4 (owner, 2026-12-18):** "An object entry of a notification filter names one unit or one collection by its stable ID." "A filter has a list of tools." "A filter stores no name pattern and no name prefix. The server refuses a request that sends an object entry that ends in `/*`." "No name decides a match of a filter." Chain: no later ADR. Effect: this change builds them. Conflict: none.
- **ADR 145 decision 14:** "A filter selects by type (`job.failed` or `job.*`), by object (a unit reference or `opentofu:shop/*`), and by a minimum severity." Chain: ADR 424 changes it. Effect: the current rule is ADR 424. Conflict: none.
- **ADR 362 decision 1 (owner) and ADR 391 decision 2 (owner):** "A name never decides a match, a grant or a rule." Chain: ADR 424 extends both. Conflict: none.
- **ADR 220 decision 11 (owner):** "An ID of another namespace answers 404". Effect: an entry with the ID of another namespace answers 404, the same answer as an unknown ID. Conflict: none.
- **ADR 72, ADR 322:** no conversion before the first tag. Effect: the baselines change in place. Conflict: none.
- **ADR 73:** the tool-neutral APIs may break before 1.0. Effect: the filter wire shape changes. Conflict: none.
- **ADR 250 (owner):** a test for each layer of security code. Effect: a hostile table for the handler, the service, the store codec and adapter, and the match. Conflict: none.

## Open questions

none

Questions considered and answered:

- RFC 146 open question 3 (does `Notification.Object` of the settings notices change?): no. ADR 424 decides only the filter. The filter gets the entry kind `settings`, which matches the object `NotificationsObject` of the scope of the notification. The scope is the namespace ID, so no stored name decides the match.
- RFC 146 open question 4 (who reads the collections of a unit?): the router, through `FilterObjects.FilterUnit`, when it routes the notification. So a move of a unit between collections takes effect for the next notification. ADR 424 "Not decided here" leaves this to this change.
- RFC 146 open question 5 (an interim check of the namespace part): no. This change lands the form.
- Does a tool entry match a notification that is not about a unit? No. A tool selects a live unit of the scope only.
- What does a restored backup with an entry of a unit that the installation does not have do? The entry reads as `missing` and matches nothing.
- Does the denial limiter keep one entry for many refusals? Yes, in its window, as for the other refusals of these routes.

Second pass: no model of another provider was available to this session. The failure modes listed above, and the hostile cases of RFC 146, are the result of the author's own pass.
