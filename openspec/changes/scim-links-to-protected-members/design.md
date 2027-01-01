## Context

ADR 491 accepts option A. A pending link cannot authorize a provider to change an existing protected principal.

## Decisions

1. **A pending link.** A create for a person with protected rights makes the SCIM user with the state `pending` of its link. The test of protected rights is the one of the change `scim`. The state is in the row of the SCIM user. A new pending link sends one notification.
2. **No write before the confirmation.** A write other than a termination or an `active: true` answers 403 `scim.link-pending`, with a denied audit entry. A SCIM group can hold a pending user. The server stores the member and does not run the applier for the person, so a group request does not fail. The confirmation applies the groups.
3. **A termination waits.** Answer 403 `scim.link-pending`. Record the event and effective access in `unappliedTerminations` in the same transaction. Alert the assigned responder at once. Escalate to a second responder if unanswered, with a 15-minute acknowledgement target. Deduplicate repeats independently of escalation. Keep the case across restart and restore. A later `active: true` cannot clear the case or another source of disable.
4. **The confirmation.** Refuse self-approval. Recheck the immutable subject, principal ID and reach at commit. The caller needs `server:manage-sign-in`, a fresh step when `freshAuthEnabled` is on, and a reach that covers the reach of the person. The reach covers each mapped group of the person too. The body names the user, the principal, the groups and `terminationWaits`, as the caller saw them. So a termination that comes after the read of the list does not turn a confirmation into a disable. When one differs now, the answer is 409 and nothing changes. A waiting termination applies in the same transaction, with the guard of the last site administrator. When the guard refuses, the link is confirmed and the termination stays in `unappliedTerminations`. One link that is not valid refuses the whole batch.
5. **The refusal.** The caller needs the same reach. Record evidence for a false match or an independent disable before closing any incident. The link ends, and the person goes to `refusedUsers`. A new create for the same subject answers 403 `scim.protected-person` until a person removes that entry.

## Contract

| Method and path | Answer |
| --- | --- |
| `GET /api/server/scim-connections/{id}/pending-links` | 200 with `links`: `userId`, `principalId`, `displayName`, `subject`, `groupIds`, `signedInThroughProvider`, `terminationWaits` |
| `POST /api/server/scim-connections/{id}/pending-links/confirm` | 204. The body is `{"links":[{"userId","principalId","groupIds","terminationWaits"}]}`, at most 100. 403 `scim.reach-too-small`. 409 `scim.link-changed` |
| `DELETE /api/server/scim-connections/{id}/pending-links/{userId}` | 204. 403 `scim.reach-too-small` |

```go
ListPendingLinks(ctx context.Context, id ConnectionID) ([]PendingLink, error)
ConfirmLinks(ctx context.Context, id ConnectionID, links []LinkConfirmation, check CallerCheck, e audit.Entry) error
RefuseLink(ctx context.Context, id ConnectionID, user UserID, check CallerCheck, e audit.Entry) error
```

NEW sentinels: `ErrLinkPending`, `ErrLinkChanged`. NEW column: `link_state` of `scim_users`.

## Layers

- Handler: the strict decode, the limit of 100 links, the freshness.
- Service: the reach of the caller at the point of use.
- Store: the reach again in the transaction, the state of the link in each write of the user, and the connection ID in each statement.
