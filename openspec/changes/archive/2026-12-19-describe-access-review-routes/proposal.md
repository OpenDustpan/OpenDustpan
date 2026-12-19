---
version: 1
---

Issue: #3105.

## Why

**Persona: security auditor.** The access-review export is served, but the API description does not have it. The generated clients have no method for it, `make generate` and `make clients-check` do not see a change of its shape, and a client cannot find it in the published description.

The five routes sit at `/api/server/...`, outside the prefix of the tool-neutral REST API. ADR 210 decision 1 moves each route of that API under `/api/dustpan/v1/` before the first tag, with no alias. The test of the route classes already lists the five routes as not moved, with their new paths. A route under the prefix must have a label, or the server does not start. So the move puts the routes into the description.

## What Changes

- The five access-review export routes move to the paths that the not-moved list gives, and leave that list:
  - `GET /api/dustpan/v1/access-review`
  - `GET /api/dustpan/v1/namespaces/{namespace}/access-review`
  - `GET /api/dustpan/v1/namespaces/{namespace}/collections/{collection}/access-review`
  - `GET /api/dustpan/v1/namespaces/{namespace}/unit-access-review`
  - `GET /api/dustpan/v1/principals/{principal}/access-review`
- Each route gets a label: an operation ID, the tag `access-review`, the kind of its object, its query parameters and the schema of a page (`AccessReview`). The row schema of the caller grant list and of the export is one schema, `AccessReviewRow` (it was `OwnGrant`), because both routes answer the same Go type.
- The export reads `cursor` and `limit` only, not `prefix`, because the label declares no `prefix`.
- The description is regenerated with its generator. The docs, the e2e steps and the unit tests use the new paths.
- A new unit test observes a success answer of the collection export.

The check that a served route is described already exists: `TestEveryRouteHasOneClass` puts each served route in exactly one class (described, undescribed with a reason, outside by design, or not moved), and the not-moved list can only shrink.

Breaking change: the old paths answer 404. No tag shipped them (ADR 73), so the server keeps no alias. The console reads these routes and must move to the new paths before the next server tag.

Upgrade path: none.

## ADR check

- ADR 210 decision 1 and its move table: the routes move under `/api/dustpan/v1/` with no alias. This change follows it.
- ADR 52 decisions 10, 11, 13 and 14: the actions, the objects, the query and the audit entry of the export do not change.
- ADR 73: no tag shipped the old paths, so no alias.

## Open questions

none
