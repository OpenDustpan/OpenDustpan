---
version: 2
---

No issue: follow-up of #4775, lead decision 2026-12-05.

## Why

**Persona: site administrator.** A break-glass account is a recovery path. The change break-glass-disable-notice tells every administrator when one administrator disables a break-glass account. A delete removes the same recovery path, and today it sends no notice. The lead decided on 2026-12-05 that a delete also sends a notice.

The user path this change must make work:

1. **API.** An administrator deletes one of two working break-glass accounts. The guard of keep-two-working-break-glass accepts it.
2. **Notification.** The administrators get one notice of type `break-glass.deleted`. For a namespace account, the administrators of that namespace and of the installation get it. It names the account, the actor and the number of working break-glass accounts that stay.
3. **One record.** The delete, its audit entry and the notice commit in one store transaction.
4. **One path.** Only the delete with notice deletes a break-glass account. The service and the store refuse a plain delete of one.
5. **Restore.** A restore that replays a delete from maintenance mode appends the notice in the replay transaction, with the same dedupe key.
6. **Docs page.** The guide for break-glass accounts names the delete notice.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The notice cannot be stored. | The delete is not stored. The answer is 500 with the code `principal.break-glass-notice-failed`. The audit log records the refused delete. | `GET /api/server/principals/{id}` |
| The store cannot write the delete and the notice in one transaction. | The delete is not stored. The answer is 500 with the code `principal.break-glass-notice-unavailable`. | `GET /api/server/principals/{id}` |

## What Changes

- A NEW notification type `break-glass.deleted` in pkg/notify/notify.go, next to `break-glass.disabled`, with its line in `Types()`.
- A NEW method `DeleteBreakGlassWithNotice` of the port `principal.BreakGlassNoticeStore` (from break-glass-disable-notice). Both SQL stores meet it.
- A NEW method `DeleteBreakGlass` of `principal.Service`. It uses the same input checks, the same actor rules and the same recipients as `DisableBreakGlass`.
- `Service.DeletePrincipal` and `Store.DeletePrincipal` refuse a break-glass target with `ErrBreakGlassNeedsNotice`. The namespace delete path (`endNamespacePrincipal`) refuses it too.
- The delete handler calls `DeleteBreakGlass` for a break-glass target and `DeletePrincipal` for any other target.
- The recipients, the attributes, the summary template, the scopes and the dedupe rules are those of break-glass-disable-notice. The attribute `disabled.at` is `deleted.at`, and the dedupe key starts with `break-glass.deleted/`.
- The restore replay of a delete appends the notice, as the replay of a disable does in break-glass-disable-notice. The notice and the replay audit entry hold `restore.id` and `journal.id`, and the actor is `restore-replay`.
- The guide for break-glass accounts names the delete notice.

Out of scope:

- The guard of the delete (change keep-two-working-break-glass).
- The disable notice (change break-glass-disable-notice, PR #4775).
- A notice for a sweep. No sweep of break-glass accounts exists on main. A later change that adds one uses this path.

Depends on:

- break-glass-disable-notice

## Usability

- The delete notice has the same shape as the disable notice. A reader or a sink rule that handles one handles the other.
- The notice names the number of working break-glass accounts that stay. The reader needs no extra call.
- A failed notice refuses the delete. The account stays, so the administrator can try again.

## What main already does

- The store deletes a principal of the installation in `endRecord`. ((read only) `internal/store/postgres/principals.go:222 (func DeletePrincipal)`, (read only) `internal/store/sqlite/principals.go:245 (func DeletePrincipal)`)
- The service deletes a principal after its guard, and sends a namespace principal to `endNamespacePrincipal`. (`pkg/principal/service.go:399 (func DeletePrincipal)`, `pkg/principal/namespace.go:149 (func endNamespacePrincipal)`)
- The delete route. (`internal/api/server/principals.go:981 (func deletePrincipal)`)
- The catalog of notification types. (`pkg/notify/notify.go:103 (const BreakGlassUsed)`, `pkg/notify/notify.go:131 (const MembershipMassRemoval)`)

## Lead decisions that apply

- **Lead decision, 2026-12-05 (N1 of the rev2 review of #4775):** "A delete of a break-glass account also sends a notice." It is a separate change and a separate pull request.
- **D1 (lead, 2026-12-05):** the replay actor is the fixed value `restore-replay`, and no subject goes into the notice. The notice attributes and the audit entry hold the restore operation ID and the journal entry ID, so that an operator can find the original delete.
- **D2 (lead, 2026-12-05):** a notice that comes two times is better than a notice that never comes. The notifications reference page says that sinks dedupe on the dedupe key, and that a restore can deliver a notice again (task 3.2).

## ADR check

Search: `rg -n -i 'break-glass' docs/adr`.

**ADR 306: Break-glass: the session limit, the mass-suspension alert and the disable rules** (owner-tagged (all decisions)).

- Decisions that apply: 4 (current), 5 (current), 6 (current).
- Changed by: -. Chain to the end: none.
- Quote, decision 4: "Each disable writes an audit entry. Each disable notifies the other admins."
- Quote, decision 6: "Delete and sweep follow the same "not the last one" rule."
- Quote, decision 5: "Disable works in maintenance mode."
- Effect: Decision 4 names the disable. This change adds the same notice for a delete, which decision 6 puts under the same rule. It adds a notice and removes no rule.
- Conflict: none.

**ADR 145: One notification model with sinks for email, chat and signed webhooks** (not owner-tagged).

- Decisions that apply: 7 (current).
- Quote, decision 7: "The store of each domain appends the notifications of a change in the transaction of the change, as it appends the audit entries."
- Effect: The store appends the notice in the transaction of the delete.
- Conflict: none.

**ADR 74: No phone-home** (not owner-tagged).

- Effect: The notice goes to the outbox and to the sinks that the operator configures.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Which recipients? The same as the disable notice: the administrators of the installation, and for a namespace account also the administrators of that namespace.
- Which actor? The same rules as the disable notice, with the fixed bootstrap actor.
- Does the sweep get a notice? No sweep exists on main. A later sweep uses this path.
