---
version: 1
---

Issue: #3547.

## Why

**Persona: site administrator.** An administrator deletes a service principal and someone makes a new principal with the same subject. A job that the deleted principal started must not run with the grants of the new principal.

Today the job stores the subject of its starter. The credentials route reads the starter with `GetPrincipalBySubject(ctx, j.StartedBy)`, and the token store resolves the starter of the job from the same subject. The subject is unique only among principals that are not deleted, and the creator of a principal chooses it. The steps:

1. Service principal `ci` starts a job that waits for approval.
2. An administrator deletes `ci`. Someone makes a new principal with the subject `ci`.
3. The job is approved. A runner claims the phase and asks for credentials.
4. The route issues a token for the new principal, and the grants of the new principal are checked. The store and service checks pass, because both sides resolve the same subject.

The record of the refusal that the user needs: `GET /api/dustpan/v1/namespaces/{namespace}/audit` shows the entry of the refused request with the reason `starter-gone`.

Evidence: the issue names `internal/api/runnerapi/session_credentials.go:198`, `pkg/store/sqlite/jobtokens.go:226` and `pkg/store/postgres/jobtokens.go:222`.

## What Changes

- A job stores `startedByID`, the stable ID of the principal record of its starter, next to `startedBy`. `Service.Start` reads it with `PrincipalIDs.IDOf` at the start. A starter with no record stores no ID.
- The credentials route reads the starter by this ID (`StarterRecords.GetPrincipal`), refuses a job with no ID or a starter that is deleted with the reason `starter-gone`, and checks that the record that the store returned has the ID of the job.
- The token store resolves the job starter by this ID in the issue and in the read. A starter that is deleted, or a job with no ID, gives `ErrInvalid` at the issue and `ErrNotFound` at the read.
- The subject stays in the job as a label. Approval and confirmation checks that compare subjects do not change.

Out of scope: the approval and rejection checks that compare the subject of the actor with `StartedBy`.

Upgrade path: none. No tag shipped the old shape, so a job in the store needs no conversion (`internal/store/AGENTS.md`).

## ADR check

**ADR 362, decision 1 (owner):** "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it. A name is a label for people only."
- Effect: the job stores the stable ID of its starter. Conflict: none.

**ADR 369, decision 6 (owner):** "A retry keeps the actor and gets a new credential. It stops when the actor was revoked."
- Effect: a deleted actor stops the issue, and the refusal writes an audit entry. Conflict: none.

**ADR 322:** no migration and no compatibility code before the first tag. Effect: the job body changes in place. Conflict: none.

## Open questions

none

Questions considered and answered:

- What does a job with no starter ID do? The job gets no token. A starter with no principal record, for example a bootstrap administrator, had no record before either, so the old route refused it as well.
- Does the disabled-starter rule change? No. The route and the store still refuse a disabled starter.
