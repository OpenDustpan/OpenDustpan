## Context

This text describes option A of the proposal. It is a draft until the owner answers.

## Decisions

1. **A pending link.** A create for a person with protected rights makes the SCIM user with the state `pending` of its link. The test of protected rights is the one of the change `scim`. The state is in the row of the SCIM user.
2. **No write before the confirmation.** A write other than a termination answers 403 `scim.link-pending`, with a denied audit entry.
3. **A termination waits.** It answers 403 `scim.link-pending`. In the same transaction, the server adds it to `unappliedTerminations` and sends one critical notification. A repeat sends no second one in 24 hours. An `active: true` removes it.
4. **The confirmation.** The caller needs `server:manage-sign-in`, a fresh step when `freshAuthEnabled` is on, and a reach that covers the reach of the person. The body names the user, the principal and the groups that the caller saw. When one differs now, the answer is 409 and nothing changes. A waiting termination applies in the same transaction, with the guard of the last site administrator.
5. **The refusal.** The caller needs the same reach. The link ends, and the person goes to `refusedUsers`.

## Contract

| Method and path | Answer |
| --- | --- |
| `GET /api/server/scim-connections/{id}/pending-links` | 200 with `links`: `userId`, `principalId`, `displayName`, `subject`, `groupIds`, `signedInThroughProvider`, `terminationWaits` |
| `POST /api/server/scim-connections/{id}/pending-links/confirm` | 204. The body is `{"links":[{"userId","principalId","groupIds"}]}`, at most 100. 403 `scim.reach-too-small`. 409 `scim.link-changed` |
| `DELETE /api/server/scim-connections/{id}/pending-links/{userId}` | 204. 403 `scim.reach-too-small` |

```go
ListPendingLinks(ctx context.Context, id ConnectionID) ([]PendingLink, error)
ConfirmLinks(ctx context.Context, id ConnectionID, links []LinkConfirmation, check PersonCheck, e audit.Entry) error
RefuseLink(ctx context.Context, id ConnectionID, user UserID, check PersonCheck, e audit.Entry) error
```

NEW sentinels: `ErrLinkPending`, `ErrLinkChanged`. NEW column: `link_state` of `scim_users`.

## Layers

- Handler: the strict decode, the limit of 100 links, the freshness.
- Service: the reach of the caller at the point of use.
- Store: the reach again in the transaction, the state of the link in each write of the user, and the connection ID in each statement.
