# A job token makes the start-up reads of the Pulumi CLI

## Why

A Runner operator wants to run a Pulumi program in a job. The Pulumi CLI reads
the user of its token first. The server answers 403 to a job token, and each
command stops. No grant helps, because the rule of job tokens refuses the read
for every person.

## What changes

- `GET /api/user` answers a job token of a live job. The answer has the name of
  the job and the organization of the job, and nothing else.
- `GET /api/user/organizations/default` answers a job token with the organization
  of the job.
- The stored grants of the person who started the job must still open the
  namespace. A refusal answers 403 and writes a denied audit entry.
- The answer names the grant and the item of the token limit in headers. The
  field `tokenLimit` of a job lists the read.
- The user documentation lists the read.

The answer to a person does not change.

## ADR check

- **ADR 445** decision 1 (owner): "the answer has only the name and the
  organization of the job." Decision 4 (owner) adds the default
  organization. Decisions 2 and 3 (PM) give the limits. This change builds them.
- **ADR 428** decision 2 (PM): "The token adds no action." This change keeps it.
- **ADR 250** (owner): each layer stops the attack alone. The design lists the
  layers.

## Open questions

none
