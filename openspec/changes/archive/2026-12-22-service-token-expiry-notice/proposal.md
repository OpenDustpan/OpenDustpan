---
version: 1
---

Issue: #4152 (the token part).

## Why

**Persona: namespace administrator.** A namespace administrator wants to learn that the token of a pipeline expires before the pipeline fails. Today the server warns the owner of a personal access token only. A service principal reads no warning, and nobody else gets one.

The user path this change must make work:

1. **Docs page.** The administrator reads "Get told before a service token expires" in `docs/guides/notification-destinations.md`.
2. **API.** The administrator makes a destination and a subscription with the type `service-token.*`.
3. **Server.** The hourly check finds a token of a service principal of the namespace that expires in 14 days or less.
4. **Receiver.** The destination gets one signed warning that names the token and its service principal.

Errors the person may hit, and the one command that helps:

| Error | What the person sees | The command that helps |
| --- | --- | --- |
| The creator of the subscription cannot list the tokens | No warning. The audit log has a denied entry for `namespace:manage-principal-tokens` | `GET /api/audit/entries` |

Evidence for the claims above:

- The check on main skips each token that is not personal. Proof: `eligible` in `internal/tokenwarnsvc/service.go` on main tests `t.Kind == accesstoken.KindPersonal`.
- No subscription gets `token.expiry-warning`. Proof: `Route` and `BeforeAttempt` in `pkg/notify/route.go` refuse the type.

## What Changes

- The hourly token check also reads the tokens of the service principals of a namespace, and writes `service-token.expiry-warning` in the scope of the namespace.
- To read this type, a principal needs `namespace:read` and `namespace:manage-principal-tokens`.
- A namespace that takes no warning does not stop the warnings of the others. The run still fails at its end, and the next run tries again.

Out of scope:

- The email to the owner of a personal token: #4153. This change keeps the rule that a personal warning goes to no destination of a namespace.
- A service principal of the installation: its warnings need destinations of the installation, #5577.

## Usability

- The subscription is one more step for a namespace that already has a destination. A subscription with an empty filter gets the warnings too.

## ADR check

**ADR 53: Access token life cycle, inactivity disable and expiry warnings** (not owner-tagged; its context records answers of the owner).

- Decision 12: "An expiry event and its webhook come with RFC 23 in milestone 5." This change builds it for the tokens of the service principals of a namespace.
- Conflict: none.

**ADR 145: One notification model with sinks for email, chat and signed webhooks** (not owner-tagged).

- Effect: a new type in the catalog, with the outbox, the subscriptions and the dispatcher as they are.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Why a new type and not `token.expiry-warning`? The router refuses that type for each subscription, so that a personal warning can never reach a namespace. A new type keeps this rule with no exception.
- Who can read the warning? The people who can list the tokens. The name of a token is not visible to each reader of the namespace.
- Which levels? The same as for a personal token: 14 and 3 days (ADR 69 decision 5).
