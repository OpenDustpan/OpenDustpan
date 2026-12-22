Issue: #3678.

## Why

**Persona: site administrator.** A site administrator reads the audit log of the installation (`@server`) to see who tried to revoke grants.

The user path:

1. **API.** A signed-in caller sends `DELETE /api/server/grants/{id}` with an ID that is not a grant ID, an ID that names no grant, or the ID of a grant whose object has no grant actions. Each answers 404.
2. **API.** The administrator reads `GET /api/dustpan/v1/audit?organization=@server`.
3. **Docs page.** `docs/guides/audit-log.md`, "The limit on repeated denials".

| Error | What the person sees now | The command that helps |
| --- | --- | --- |
| A script repeats a refused revoke. | One failure entry for each call, with no bound. The installation chain grows with each call. | `GET /api/dustpan/v1/audit?organization=@server` |

Evidence on main:

- `internal/api/server/access.go` `auditGrantRefusal` calls `appendServerChange` for each refusal. `appendServerChange` calls `h.audit.AppendServer` directly (`internal/api/server/audit.go` `appendServerChangeReason`). No limiter is on that path.
- `serveRevokeGrantByID` writes one more failure entry for each ID that is not a grant ID through `appendObjectChange`, also with no limiter.

## What changes

- Each refused revoke by grant ID records a denied entry through the shared denial limiter (`h.guard.RecordKeyed`). The first refusal of a window for the caller, the action, the object kind and the cause writes the entry. The next entry of that key holds the count of the others.
- The cause is a fixed code of the limiter key: `grant-id-invalid`, `grant-unknown` or `grant-object-unknown`. A flood of one cause does not hide another cause.
- The reason names the grant as `access.GrantIDRef` gives it (`grant:<id>` or `grant:invalid`) and the cause. It never holds request text that is not a grant ID.
- The answer to the caller does not change: 404 with the same body.

Out of scope: the refusals that the access service returns after the revoke starts (an escalation, the last site administrator). They keep their entries.

## ADR check

- ADR 382 decision 1 (owner): "A domain refusal that the same caller can repeat [...] goes through the shared denial limiter. The first refusal of a key in a window writes the audit entry." This change applies it.
- ADR 382 decision 2 (owner): "The limiter drops no refusal from the count." The change uses the limiter as is, so each refusal stays in the count.
- ADR 250 decision 3, extended by ADR 382: every denial goes to the audit log, as the first entry or as a count. The "Current rule" column of `docs/adr/INDEX.md` for ADR 250 names ADR 382 and ADR 396. ADR 396 extends decision 5 (fail closed), which this change does not touch: the answer stays 404.

## Open questions

none

## Considered questions

- The object of the entry: the refusal recorder takes an `identity.Object`, and no object kind names a grant. The resolver uses the installation object, and the serve layer uses the object of the route. The grant goes into the reason, so the administrator still sees which grant.
- The outcome changes from `failure` to `denied`: a refusal of the request is a denial in every other path of the limiter, and the docs list it so.
- Each cause has its own key, so a flood of IDs that are not grant IDs cannot hide a probe of real grant IDs in the same window.
