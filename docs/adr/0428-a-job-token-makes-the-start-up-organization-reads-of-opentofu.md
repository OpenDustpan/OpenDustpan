# 428. A job token makes the start-up organization reads of OpenTofu

Status: accepted · 2026-12-19. Records a decision of the project owner of 19 December 2026

Changes:

- Changes ADR 401 decision 3: a unit job token and a discovery job token may also make two read-only organization calls. The calls go to the organization of the job only.
- Changes ADR 100 decision 20: the limit of a job token now holds the unit of the job. It also holds the two start-up reads of its own organization.

Changed by:

- ADR 445 extends decision 1: a job token may also make the read of the user that the Pulumi CLI sends at its start.

## Context

ADR 401 decision 3 limits a job token. A unit job token reaches the unit of
the job. A discovery job token reaches the namespace of the job and the
change order of the job. "A call outside the limit fails closed, and the
server writes the denial to the audit log."

OpenTofu with a `cloud` or `remote` backend makes two read-only calls at
start-up, before it touches the workspace:

- `GET /api/v2/organizations/{organization}/entitlement-set`
- the organization read that ADR 374 decision 1 names.

On 19 December 2026 the router of the TFE-compatible API serves the first
call (`internal/api/tfe/routes.go`). It has no route
`GET /api/v2/organizations/{organization}`. The change that applies this
ADR confirms, with the e2e suite and real OpenTofu, which organization read
OpenTofu makes.

Neither call is on the unit of the job, so the job token gets a denial, and
OpenTofu stops before the plan. This blocks task 3.1 of the OpenSpec change
`concurrent-applies-merge-tfe`, which uses the job token of each runner job
as the credential of OpenTofu.

The PM asked the project owner on 19 December 2026 to allow these two
calls. The owner answered: "Yeah, sure." The owner added a condition:

```text
"But it should be very obvious to users when they're granting the thing in
the first place."
```

ADR 374 decision 1 decides who gets an answer from these two routes: a
principal with a grant on a collection or a unit in the namespace. Each
other caller gets the same 404 as for an unknown namespace. This ADR does
not change that rule. The job token acts as the principal that started the
job, so the rule of ADR 374 decision 1 applies to it as to any token of that
principal.

## Decision

1. **Two more calls in the limit of a job token (owner, 2026-12-19).** A
   unit job token and a discovery job token may also make these calls:
   - `GET /api/v2/organizations/{organization}/entitlement-set`
   - the organization read of ADR 374 decision 1, as OpenTofu sends it at
     start-up.

   Only for the organization of the job: the namespace that holds the unit
   of the job, or the namespace of a discovery job. A call for another
   organization fails closed, as each call outside the limit, and the
   server writes the denial to the audit log. Nothing else changes in the
   limit.
2. **The token adds no action (PM).** The limit only narrows. The normal
   authorizer confirms each of the two calls with the stored grants of the
   principal that started the job. ADR 374 decision 1 decides the answer: a
   grant on a collection or a unit of the namespace opens it, and each
   other caller gets the 404 of an unknown namespace.
3. **A person sees the limit before the start (owner, 2026-12-19).** Where
   a person starts a job or sets up a runner pool, the API, the console and
   the user documentation list what a job token can do, these two reads
   included. The API of a job shows the limit of its token. The answer to
   "why was this allowed" for each of the two reads names the stored grant
   of the principal and the item of the token limit.

## Consequences

- ADR 401 and ADR 100 get a "Changed by" item for this ADR.
- ADR 374 does not change, and gets no link.
- Task 3.1 of `concurrent-applies-merge-tfe` can use the job token as the
  credential of OpenTofu.
- The change that adds the two calls to the limit adds, in the same pull
  request, the list of the token limit to the job API, the console view of
  the start and the user documentation.
