---
version: 1
---

Issue: #3745.

## Why

**Persona: namespace administrator.** A Namespace administrator wants to set the owners, the on-call text and the links of a collection once, so that each stack and workspace in the collection reads them through the context chain (unit, collection, namespace). Today the chain has a collection step, but no route sets it, so the step is always empty.

The user path this change must make work:

1. **Docs page.** The administrator reads "Set the context of a collection" in `docs/guides/context.md`.
2. **API.** `PATCH /api/dustpan/v1/namespaces/{namespace}/collections/{collection}/context` sets the context. `GET` reads it, `DELETE` clears it.
3. **API.** `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/context` of a unit in the collection resolves the owners from the collection.
4. **Console.** Out of scope: the console reads the same routes.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The collection does not exist, the name is not valid, or the caller cannot read it | `404 context.object-not-found` | `GET /api/dustpan/v1/namespaces/{namespace}/collections` |
| The caller reads the collection but holds no `collection:set-context` | `403` | `GET /api/server/namespaces/{namespace}/grants` |
| A field over its limit | `400 context.invalid`, the message names the field and the rule | the same `PATCH` with a shorter value |

Evidence for the claims above:

- The route is missing on main. Proof: #3745 (`PATCH .../collections/<collection>/context` answers 404 `server.route-not-found`), and `rg -n 'collections/\{collection\}/context' internal/api` on main gives no hit.
- The action exists and nobody can hold it. Proof: `pkg/access/access_test.go` on main lists `identity.ActionCollectionSetContext` in `unclassifiedActions` ("no role holds it").
- The store already keeps a collection context under the stable ID of the collection. Proof: `internal/store/postgres/objectcontext.go` `resolveContext` reads the collection ID for `objectcontext.KindCollection` and keys the row with it (the SQLite adapter matches).

## What Changes

- Add the routes `GET`, `PATCH` and `DELETE /api/dustpan/v1/namespaces/{namespace}/collections/{collection}/context` to the context adapter, with their API description labels.
- The route resolves the collection by its name in the namespace of the path, with its stable ID, before any authorization check. An unknown, invalid or damaged collection answers the one 404 of an unknown object.
- Classify `collection:set-context`: family data, held by `maintainer` (and so by `admin`, `account-administrator` and `site-administrator`).
- Regenerate `internal/api/apidesc/openapi.json`.
- Update `docs/guides/context.md` and `docs/reference/inventory-api.md`.
- Add e2e steps to the context scenario of the real-CLI suite.

Out of scope:

- The `Idempotency-Key` header: the other context routes do not take it yet.
- A route by collection ID: the collection routes of main name a collection by its name.

Depends on:

- none.

## Usability

- A collection that is deleted and made again with the same name starts with no context. The guide says so.

## What main already does

- The context chain of a unit has a collection layer. (`internal/api/objectcontext/source.go` `requestSource.Chain`)
- The domain names the read and set actions of a collection. (`pkg/objectcontext/readapi.go` `ReadAction`, `SetAction`)
- The store keys the context of a collection by its stable ID. (`internal/store/postgres/objectcontext.go` `resolveContext`)

## ADR check

- **ADR 160 decision 16 (not owner-tagged).** "| Set or clear the API context of a collection | `collection:set-context` (new) | collection |" and "| Read the context of a collection | `collection:read` | collection |". Changed by: ADR 166 changes decisions 8, 13, 16 and 18; ADR 210 changes; ADR 286 changes; ADR 366 changes decision 14. Current rule: this ADR with ADR 166, 210, 286, 366. The routes use these actions. No conflict.
- **ADR 166 (not owner-tagged).** "| `collection:set-context` | data | `maintainer`, `admin`, `account-administrator`, `site-administrator` |" and "**`collection:set-context` goes with the roles that manage collections.** The maintainer creates, changes and deletes collections. A writer does not." Changed by: ADR 210 changes; ADR 286 changes. The change gives the action to `maintainer` and the data family. No conflict.
- **ADR 210 decision 3 (not owner-tagged).** "An object of a namespace | `/api/dustpan/v1/namespaces/{namespace}/<collection>[/{id}]`" and the mapping "`/api/inventory/namespaces/{namespace}/collections[/{collection}]` | `/api/dustpan/v1/namespaces/{namespace}/collections[/{collection}]`". Changed by: ADR 247 extends; ADR 286 changes. The context of a collection is a sub-resource of that path. No conflict.
- **ADR 362 decision 1 and ADR 391 (owner-tagged).** "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it." The store keys the row by the collection ID; the path name is a label that the route resolves. No conflict.
- **ADR 250 (owner-tagged).** Defense in depth: the route checks the name at the boundary, checks the row that the store answers, and carries the stable ID on the authorization object. Each guard has a removal test. No conflict.

## Open questions

Open questions: none.

The questions considered:

- Which path? ADR 210 decision 3 and the issue: `.../namespaces/{namespace}/collections/{collection}/context`.
- Which roles? ADR 166 names them.
- Does the store need a change? No: both adapters key a collection context by the collection ID.
- What happens to the context when the collection is deleted? The row stays under the old ID, and no route or read reaches it; a new collection with the same name has a new ID and starts empty (ADR 391). Main keeps the same behavior for the owner read (`ownerEntry` skips a row of a collection that no longer exists).
