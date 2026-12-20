## Context

The context adapter (`internal/api/objectcontext`) serves the namespace and unit routes from one table. Its target holds the namespace, the authorization object and the context reference. The writer and the reader of `pkg/objectcontext` and both SQL adapters accept a collection reference already.

## Decisions

1. **Three rows in the route table.** `collectionContextRoutes` adds `GET` (reads: `collection:read`), `PATCH` and `DELETE` (reads: `collection:read`, actions: `collection:set-context`). The namespace read runs first, as for every route of the adapter.
2. **A resolver that finds the stable ID.** `resolveCollection` parses the name with `collection.ParseName` (an invalid name never reaches the store), reads the collection with `collection.Service.Get`, and refuses a row of another namespace, of another name key, or without a valid stable ID. The target object is `identity.CollectionObject(ns, name).WithCollectionID(id)`, so the authorizer gets the stable ID. Every refusal answers the 404 of an unknown object, with the same body as for a unit.
3. **No collection service, no route.** A server with no collection service answers 404 on the routes.
4. **The action gets its family and roles** in `pkg/access` (ADR 166).

## Contract

| Method and path | Reads | Action | Body | Answers |
| --- | --- | --- | --- | --- |
| `GET /api/dustpan/v1/namespaces/{namespace}/collections/{collection}/context` | `namespace:read`, `collection:read` | - | none; `include` query | `200` context document |
| `PATCH` same path | `namespace:read`, `collection:read` | `collection:set-context` | `UpdateContextRequest` | `200` `ContextEntry`; `400 context.invalid`, `400 request.body-invalid`, `403`, `404 context.object-not-found` |
| `DELETE` same path | `namespace:read`, `collection:read` | `collection:set-context` | none | `204`; `404 context.not-set`, `403`, `404 context.object-not-found` |

Operation IDs: `getCollectionContext`, `updateCollectionContext`, `deleteCollectionContext`. No ETag. No paging. No stored schema changes.
