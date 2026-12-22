# A job token has a fixed list of routes

## Why

A step of a plan runs code of the unit before a person approves a change, and that
code can use the job token. The list of actions bounds the token, but one action can
open many routes. `unit:read` opens the views of the console, the triggers, the
dependents and the settings of the unit. A run does not need them. Each new route with
an action of the list is open to a job token on the day that it lands.

The error texts tell a job to read its job. The job token could not do that, because
the route also needs `namespace:read`.

## What changes

- The server has a fixed list of the routes that a job token can call: the routes that
  the Pulumi CLI and OpenTofu call in a run, the claims, the shared outputs of a unit
  and the document of the own job. It answers 403 on each other route, and the text
  names the page with the list. It writes a denied audit entry that names the route.
- A test reads the route tables and fails for a route with no decision.
- A job token can read the document of its own job. The document names no person. The
  token reads nothing of another job.
- A new guide lists the routes for the authors of steps and hooks.

A person sees no change.

## ADR check

- **ADR 100 decision 20**: the job token acts for the person who started the job. This
  change only takes routes away, and it adds one read: the own job.
- **ADR 445 decision 1** (owner): a read of a job names no person. The document of the
  own job follows this rule.
- **ADR 250** (owner): each layer stops the attack alone. The design lists the layers.
- **ADR 17**: each feature has a REST API. The list opens no route that only the CLI has.
- The lead accepted the list of routes and the read of the own job on 2026-12-22. The
  proposed ADR 462 holds the text of the rule, so this change adds no ADR.

## Open questions

none
