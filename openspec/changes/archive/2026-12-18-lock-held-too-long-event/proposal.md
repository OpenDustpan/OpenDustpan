---
version: 1
---

Issue: #931.

## Why

**Persona: namespace administrator.** A Namespace administrator wants to know when a lock stays on a stack or workspace for too long: an OpenTofu lock that a crashed CI job left, a Pulumi update that hangs, or a manual lock that a person forgot. Today the server keeps the lock and tells nobody, so the team finds it only when the next change fails.

The user path this change must make work:

1. **Docs page.** The administrator reads `docs/guides/long-held-locks.md`.
2. **API.** The administrator reads the namespace setting `lock.heldTooLongLimit` (default `1h0m0s`, source `default`) and changes it with `PATCH /api/dustpan/v1/namespaces/{namespace}/settings`.
3. **API.** The administrator subscribes a destination to the type `lock.held-too-long`.
4. **Server.** A lock older than the limit gives one notification at the destination. It names the stack or workspace (or the object of a manual lock), the holder and the age.
5. **Console.** Out of scope: the console reads the settings and subscriptions routes that exist.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A limit outside 1 minute to 720 hours, or not a duration | `400 settings.value-invalid`: "give a duration from 1m0s to 720h0m0s, for example 1h0m0s or 90m" | `GET /api/dustpan/v1/namespaces/{namespace}/settings` |
| No notification comes | The subscription filter does not name the type | `GET /api/dustpan/v1/namespaces/{namespace}/subscriptions` |
| A stored limit that does not parse (a restore of another version) | The check of that namespace fails closed and logs the setting and the namespace | `PATCH /api/dustpan/v1/namespaces/{namespace}/settings` |

Evidence for the claims above:

- The owner decided the event and the limit. Proof: `docs/adr/0315-container-registries-quickstart-lock-event-history-scan-and-docs-rules.md` decision 3.
- Main declares a type for the event but never appends it, and with another name. Proof: `rg -n 'LockHeldLong' pkg internal cmd` on main gives `pkg/notify/notify.go:113: LockHeldLong Type = "lock.held-long"` and `pkg/notify/notify.go:146` (the catalog) and no other hit.
- Main has no setting for the limit. Proof: `rg -n 'heldTooLong|held-too-long' --type go` on main gives no hit.

## What Changes

- Rename the catalog type `notify.LockHeldLong` ("lock.held-long") to `notify.LockHeldTooLong` ("lock.held-too-long"), the name of the owner decision. No tag shipped the old name, and no code appends it, so no compatibility code is needed.
- Declare the namespace setting `lock.heldTooLongLimit`: a Go duration from 1 minute to 720 hours, default `1h0m0s`, database layer, applied live.
- Add `internal/lockwatchsvc`: a check that reads each namespace, its limit and its locked units from the inventory projection, and appends one `lock.held-too-long` notification for each lock that is older than the limit.
- Run the check on a durable schedule `lock-held-too-long` once each minute.
- Add the docs page `docs/guides/long-held-locks.md`, a link in `README.md`, and the type in `docs/reference/notification-destinations-api.md`.
- Add the e2e step `e2e/long_held_locks_test.go` on both stores.

Out of scope:

- An automatic unlock. The issue excludes it.
- Console links and runbook links in the notification. No producer of a notification on main adds them yet.
- A stored table for the locks: the inventory projection already carries both locks with the time when the holder took each one, in both dialects.

Depends on:

- none. Durable schedules (#720) are on main. The settings resource of a namespace is on main.

Builds on (not a change):

- The inventory projection: `Entry.Lock` and `Entry.ManualLock` with `Since`.
- The notification outbox: one notification for each scope and dedupe key.

## Usability

Where the path still costs the person time or surprises them:

- The notification comes up to 1 minute after the limit, because the check runs once each minute. The page says so.
- A manual lock on a collection or a namespace that covers no stack or workspace gets no notification, because the check reads the locks through the units that they cover. The page says so.
- A lower limit gives a notification at once for each lock that is older than the new limit.

## What main already does

- The inventory entry carries the tool lock and the manual lock with their start time. (`pkg/inventory/inventory.go:45` `Entry.Lock`, `pkg/inventory/inventory.go:54` `Entry.ManualLock`)
- The unit query filters locked units before the page limit. (`pkg/inventory/unitquery.go:77` `UnitQuery.LockedOnly`)
- The outbox keeps one notification for each scope and dedupe key. (`pkg/notify/ports.go:37` `Outbox.Append`)
- Durable schedules run one instance for each tick. (`pkg/dustpan/schedules.go` `jobSchedules`)
- The issuer notices append from a schedule with a dedupe key. (like `internal/issuersvc/notice.go`)

## ADR check

Each quote is copied from the file in `docs/adr/`.

- **ADR 315 decision 3 (owner-tagged).** "The owner said: "Add `lock.held-too-long` now (namespace limit, default 1 hour)"." Consequence: "Decision 3 needs a test for the event with the limit and with the default of 1 hour." Changed by: none. Current rule: this ADR. The change adds the event, the namespace limit with the default `1h0m0s`, and the tests `TestAToolLockHeldPastTheDefaultLimitGivesOneNotification` and `TestTheNamespaceLimitApplies`. No conflict.
- **ADR 145 decision 5 (not owner-tagged).** "A new type is a change of the catalog and of the reference documentation." Changed by: ADR 146, 149, 197, 203, 204, 210, 234, 241, 248, 262, 315, 334; current rule: this ADR with them. ADR 315 extends it with this event. The change edits the catalog (`pkg/notify/notify.go`) and the reference page. No conflict.
- **ADR 145 decision 7 (not owner-tagged).** "The store of each domain appends the notifications of a change in the transaction of the change". The event reports no change: it reports the age of a lock. `notify.Outbox.Append` exists for this case ("Append is for a notification that no domain write carries, for example a notice of a schedule", `pkg/notify/ports.go`). No conflict.
- **ADR 214 (extended by ADR 315 decision 5).** "A user-facing feature needs its docs page in the same pull request". The page is in this change. No conflict.
- **ADR 13 (not owner-tagged).** Shared code calls a stack or workspace a unit and keeps the tool models apart. The check reads the tool-neutral inventory projection only. No conflict.

## Open questions

Open questions: none.

The questions considered:

- Where is the limit? ADR 315 decision 3: a namespace setting. The settings resource of a namespace is on main.
- What is one lock? A lock and the time when its holder took it. A lock that is released and taken again has a new time, so the issue rule "a lock released and taken again starts a new count" holds. The dedupe key holds the unit ID (a stable ID) for a tool lock, and the object of a manual lock for a manual lock.
- What about several instances? The durable schedule runs one instance for each tick, and the outbox dedupe key stops a second notification even when two runs overlap. The test `TestRunsAndInstancesGiveOneNotificationForEachLock` covers it.
- What are the bounds of the limit? The check runs once each minute, so a limit below 1 minute gives no earlier notification: the floor is 1 minute. The ceiling of 720 hours (30 days) keeps a typing error from turning the event off in practice. The owner fixed only the default; the bounds follow from the schedule and are written in the page.
- What does the check do with a stored value that does not parse? It fails closed for that namespace: no notification with a limit that nobody set, an error for the run, and a log line.
