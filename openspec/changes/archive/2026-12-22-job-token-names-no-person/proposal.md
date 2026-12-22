# The answers to a job token name no person

## Why

A step of a plan runs code of the unit before a person approves a change. That
code can use the job token. The Pulumi CLI and OpenTofu read who holds a lock and
who made a state, and the answers name the login of a person. The code of a plan
does not need that login. The start-up reads of a job token already hide it.

## What changes

- An answer to a job token names the job that holds a lock or made a state, and not
  the person who started that job. When no job is known, it names
  `another-principal`.
- This covers the routes of the Pulumi CLI, of OpenTofu and of its HTTP backend, and
  the claims of a workspace. It covers the fields and the error texts.
- An answer to a person does not change. The audit log does not change.

## ADR check

- **ADR 100 decision 20**: the job token acts for the person who started the job.
  This change does not alter what the token can do. It changes only the names in the
  answers.
- **ADR 445 decision 1** (owner): the answer to a start-up read of the Pulumi CLI
  names the job and no person. This change applies the same rule to the reads after
  the start.
- **ADR 250** (owner): each layer stops the attack alone. The design lists the
  layers.
- **ADR 13**: the user-facing text keeps the words of each tool. The lock error
  keeps the text that OpenTofu reads.

## Open questions

none
