## Context

A group member may gain reach when the reach of a target principal grows after the grant. The owner decided to keep growth and flag each widened edge until a covering person acknowledges or revokes it. No flag record exists on main.

## Decisions

1. One unexported type with a constructor holds the invariant. The write path takes it, so no caller skips it.

## Risks

- A concurrent write can change the reach. The write transaction rechecks it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The store refuses a write with no proof. | Write with no proof. Expect refusal. |
| service | The service builds the proof and fails closed. | Remove the check. The refusal test fails. |
| HTTP handler | The handler validates input and maps sentinels. | Send a malformed ID. Expect 400. |

## Contract

- Table `flagged_edges`: `id` (stable ID, text), `edge_id` (the ID of the act-as edge), `approved_reach` (sorted pairs), `current_reach` (sorted pairs), `created_at`, `ended_at`, `ended_by`.
- Actions: `flag-edge:acknowledge`, `flag-edge:revoke`.
- Routes: `GET /api/server/flagged-edges`, `POST /api/server/flagged-edges/{id}/acknowledge`, `POST /api/server/flagged-edges/{id}/revoke`. Each answers 403 for a caller whose reach does not cover the edge, and 404 for an unknown ID.
- Sentinels: `ErrFlagNotFound`, `ErrFlagEnded`.
