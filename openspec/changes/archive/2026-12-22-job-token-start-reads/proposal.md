# A job token makes the start-up read of OpenTofu

## Why

A Runner operator runs plan jobs of OpenTofu workspaces. The configuration has a
`cloud` block, as the user documentation shows. `tofu init` reads the
entitlements of the organization first. The job token has no answer for that
read: the server answers 404, and OpenTofu stops with a message that the
organization does not exist. No command of the operator helps, because no grant
adds a namespace read to a job token.

## What changes

- A job token of a live job reads the entitlement set of the organization that
  holds the unit of its job. The stored grants of the person who started the job
  decide the read, as for each other token of that person.
- Each other organization answers the 404 of an unknown organization, and the
  server writes a denied audit entry.
- The answer names the grant in the header `X-Dustpan-Grant-Id`, also when it is
  a grant on the namespace or on the installation. It names the item of the token
  limit in the header `X-Dustpan-Token-Limit-Item`.
- The API of a job shows the limit of its token in the field `tokenLimit`.
- The user documentation lists what a job token can do.

Two answers for a person change, because the authorizers now pass the name of a
grant on:

- The answer of a discovery route carries `X-Dustpan-Grant-Id` when a grant on a
  collection or on a unit opened it, as the user documentation says.
- A holder of only such a grant, at a client address outside the IP allowlist,
  gets 403 from the entitlement set and not 404. The organization list of the
  Pulumi API still leaves such a namespace out and answers the others.

OpenTofu 1.10, 1.11 and 1.12 make only the entitlement read at start-up. The
server has no route for the organization read that ADR 428 decision 1 also
names, so this change adds none. The server has no discovery job, so this change
covers the token of a unit job only.

## ADR check

- **ADR 428** (current rule: this ADR). Decision 1 (owner): "Only for the
  organization of the job: the namespace that holds the unit of the job, or the
  namespace of a discovery job. A call for another organization fails closed, as
  each call outside the limit, and the server writes the denial to the audit
  log." Decision 2 (PM): "The token adds no action." Decision 3 (owner): "The API
  of a job shows the limit of its token." This change builds these decisions.
- **ADR 374 decision 1** (owner): "Each other caller gets the same 404 as for an
  unknown namespace, with the same body." This change keeps it.
- **ADR 250** (owner): each layer stops the attack alone. The design lists the
  layers.

## Open questions

none
