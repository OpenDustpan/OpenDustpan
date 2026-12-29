# Only a job that applies registers an apply claim

## Why

An apply claim reserves the resources that an apply changes. The server refuses each
later claim that shares a resource with it, and the claim of a job lives as long as
the job. A job that only plans could register a claim with its job token. A step of a
plan runs code of the unit before a person approves a change, so that code could
block the applies of other jobs on the workspace, with no apply of its own.

## What changes

- The server refuses the claim of a job that has no apply phase, with 403 and a
  denied audit entry.
- A job that plans and then applies registers its claim as before, also in its plan
  phase.
- The local wrapper acts for a person and names no job. It does not change.

## ADR check

- **ADR 100 decision 20**: the job token acts for the person who started the job, with
  less power. This change takes one power from it.
- **ADR 250** (owner): each layer stops the attack alone. The design lists the layers.

## Open questions

none
