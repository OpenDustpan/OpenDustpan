## Context

Two layers refuse a revoke by grant ID: the resolver of `DELETE /api/server/grants/{id}` (`resolveGrantObject`) and the serve function (`serveRevokeGrantByID`). Each wrote its entry with a direct append.

## Decision

Both layers call one function, `recordGrantRefusal`, which calls `h.guard.RecordKeyed` with a `grantRefusal` cause. `grantRefusal` is an unexported string type with three constants, so a caller cannot pass request text as the key code. No structure removes the need for the call itself: each refusal site must record. A mutation test covers each site.

## Contract

No port, endpoint shape or schema changes. The audit entry of a refusal: outcome `denied`, action `server:manage-access` (resolver) or the manage action of the grant object (serve), reason `revoke of grant:<id> refused: <cause>` and the route, with `; N further refusals since the last entry` when the limiter counted others.
