## Context

ADR 491 accepts option A. A pending link cannot authorize a provider to change an existing protected principal.

## Decisions

1. **A pending link.** A create for a person with protected rights makes the SCIM user with the state `pending` of its link. The test of protected rights is the one of the change `scim`. The state is in the row of the SCIM user. A new pending link sends one notification.
2. **No write before the confirmation.** A write other than a termination or an `active: true` answers 403 `scim.link-pending`, with a denied audit entry. A SCIM group can hold a pending user. The server stores the member and does not run the applier for the person, so a group request does not fail. The confirmation applies the groups.
3. **A termination waits.** Answer 403 `scim.link-pending`. Record the event and effective access in `unappliedTerminations` in the same transaction. Alert the assigned responder at once. Escalate to a second responder if unanswered, with a 15-minute acknowledgement target. Deduplicate repeats independently of escalation. Keep the case across restart and restore. A later `active: true` cannot clear the case or another source of disable.
4. **The confirmation.** Refuse self-approval. Recheck the immutable subject, principal ID and reach at commit. The caller needs `server:manage-sign-in`, a fresh step when `freshAuthEnabled` is on, and a reach that covers the reach of the person. The reach covers each mapped group of the person too. The body names the user, the principal, the groups and `terminationWaits`, as the caller saw them. So a termination that comes after the read of the list does not turn a confirmation into a disable. When one differs now, the answer is 409 and nothing changes. A waiting termination applies in the same transaction, with the guard of the last site administrator. When the guard refuses, the link is confirmed and the termination stays in `unappliedTerminations`. One link that is not valid refuses the whole batch.
5. **The refusal.** The caller needs the same reach. Record evidence for a false match or an independent disable before closing any incident. The link ends, and the person goes to `refusedUsers`. A new create for the same subject answers 403 `scim.protected-person` until a person removes that entry.

## Contract

Each management route needs `server:manage-sign-in` and uses no ETag. Writes require freshness when enabled and check reach at commit. A confirmation compares the submitted snapshot of each link with the current row. A stale snapshot refuses the batch.

| Method and path | Request and success | Errors in addition to the common errors |
| --- | --- | --- |
| `GET /api/server/scim-connections/{id}/pending-links` | No body. Integer `startIndex` starts at 1, `count` defaults to 100 and accepts 1 through 100. Sort by user ID. 200 `{"startIndex":1,"totalResults":1,"links":[{"userId":"u","principalId":"p","displayName":"Ada","subject":"idp:s","groupIds":["g"],"signedInThroughProvider":true,"terminationWaits":false}]}` | 400 `scim.invalid-value` for invalid paging |
| `POST /api/server/scim-connections/{id}/pending-links/confirm` | `{"links":[{"userId":"u","principalId":"p","groupIds":["g"],"terminationWaits":false}]}`, 1 to 100 distinct users. 204 with no body | 400 `scim.invalid-value`, 403 `scim.reach-too-small` including self-approval, 409 `scim.link-changed` |
| `DELETE /api/server/scim-connections/{id}/pending-links/{userId}` | No body. 204 with no body | 403 `scim.reach-too-small` including self-refusal |

Both writes have no paging and return 403 `mfa.fresh-step-required` for missing freshness. Common errors are 401 `auth.unauthenticated`, 403 `access.denied`, 404 `scim.not-found` for a missing connection or resource, and 500 `server.internal` for storage failure.

```go
ListPendingLinks(ctx context.Context, id ConnectionID, p Page) ([]PendingLink, int64, error)
ConfirmLinks(ctx context.Context, id ConnectionID, links []LinkConfirmation, check CallerCheck, e audit.Entry) error
RefuseLink(ctx context.Context, id ConnectionID, user UserID, check CallerCheck, e audit.Entry) error
```

All methods return `ErrNotFound` for an unknown connection. List returns the total before paging and `ErrInvalid` for bad paging. Both writes use `ErrReachTooSmall` for denied reach. Confirm returns `ErrInvalid` for an invalid batch and `ErrLinkChanged` for a stale snapshot. Refuse returns `ErrNotFound` for a missing user. A SCIM write blocked by a pending link returns `ErrLinkPending` (403 `scim.link-pending`). See tasks.md:5–6 for new conformance cases. Authentication and action checks use pkg/identity/identity.go:28,34.

SQLite and PostgreSQL add `link_state TEXT NOT NULL DEFAULT 'confirmed' CHECK (link_state IN ('pending','confirmed'))` to `scim_users`. Existing links stay confirmed. Insert a new protected link explicitly as pending. Keep the existing primary key and add an index on `(connection_id, link_state, id)` for the list. Refusal removes the pending link and records the refused user in the same transaction.

## Layers

- Handler: the strict decode, the limit of 100 links, the freshness.
- Service: the reach of the caller at the point of use.
- Store: the reach again in the transaction, the state of the link in each write of the user, and the connection ID in each statement.
