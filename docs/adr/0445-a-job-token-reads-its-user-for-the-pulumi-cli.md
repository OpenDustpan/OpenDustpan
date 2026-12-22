# 445. A job token reads its user for the Pulumi CLI

Status: accepted · 2026-12-22. Records a decision of the project owner of 22 December 2026

Changes:

- Extends ADR 428 decision 1: a job token may also make the read of the user that the Pulumi CLI sends at its start.

## Context

ADR 428 decision 1 lets a job token make the start-up organization reads of
OpenTofu. The Pulumi CLI sends other reads before it touches a stack. A
recording of the versions 3.200.0, 3.262.0 and 3.282.0 shows them. It covers
`preview`, `up`, `refresh`, `destroy` and `cancel`, with a stack name that has
the organization and one that does not:

| Call | When | Answer 403 to it |
| --- | --- | --- |
| `GET /api/user` | At the first sign-in with a token | Each command stops |
| `GET /api/user/organizations/default` | In each command | Each command stops |
| `GET /api/capabilities` | In each command | This call is public |

Each other call names the stack of the job, so the limit of the token already
covers it.

`GET /api/user` tells a person their name, their email address and each
organization that they may read. A plan runs code of the stack before a person
approved a change, so that code must not read this from the answer.

## Decision

1. **The read of the user (owner, 2026-12-22).** A job token of a live job may
   call `GET /api/user`. "the answer has only the name and the organization of
   the job. It extends ADR 428 decision 1."
2. **The limits of the read (PM, 2026-12-22).** The limit holds one route, and
   only the method `GET`, not `HEAD`. The answer has no other organization, no email address
   and no other field. It has a type of its own, so that a new field of the
   answer to a person does not reach a job. The stored grants of the person who
   started the job must still open the namespace, as ADR 428 decision 2 says.
3. **A person sees it (PM, 2026-12-22).** The list of what a job token can do
   names this read, as ADR 428 decision 3 says. The answer to "why was this
   allowed" names the grant and the item of the token limit.
4. **The read of the default organization (waits for the owner).** A job token
   of a live job may also call `GET /api/user/organizations/default`, with the
   method `GET` only. The answer is the organization of the job. It is never the
   organization that the server gives to the person who started the job.

## Consequences

- ADR 428 gets a "Changed by" item for this ADR.
- With decision 4, the Pulumi CLI runs in a job with the job token as its only
  credential. Without it, the configuration file of the CLI must name the
  default organization.
