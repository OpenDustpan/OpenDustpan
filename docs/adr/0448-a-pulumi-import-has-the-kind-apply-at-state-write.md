# 448. A `pulumi import` has the operation kind `apply` at `state.write`

Status: accepted · 2026-12-22. Records a decision of the project owner of 22 December 2026 on the operation kind of `pulumi import`.

Changes:

- Changes ADR 224 decision 16: the create of a Pulumi update has the kind `apply`, `destroy` or `refresh`, and never `import`.

## Context

ADR 224 decision 16 gives the create of a Pulumi update the kind `apply`,
`destroy`, `refresh` or `import`. The server takes the kind from the route. The
Pulumi CLI has no route for `pulumi import`. It sends the command to the route
of `pulumi up`.

A recording of the requests of the real Pulumi CLI, for `pulumi up` and
`pulumi import` against one stack, shows what a server could read:

| Version of the CLI | Route of both commands | A difference between the two commands |
| --- | --- | --- |
| 3.200.0 | `POST .../update` | No reliable one |
| 3.262.0 and 3.282.0 | `POST .../update` | `User-Agent` has `cmd=up` or `cmd=import`. The environment data of the update has the runtime name for `pulumi up` only |

Each difference is text that the client sends. A person can change it. A gate
that denies `apply` and allows `import` would then let a forged header pass.
Also, a version of the CLI with no `cmd` would have no kind.

The lead put the options to the project owner on 22 December 2026 and
recommended `apply`. The owner accepted.

## Decision

1. **The kind is `apply` (owner, 2026-12-22).** A `pulumi import` from a
   person's own CLI has the operation kind `apply` at `state.write`, always.
   The server does not read the kind from a header or from a field that the
   client sends. No fact tells the command to a gate.
2. **A gate that tests `import` there is refused (owner, 2026-12-22).** A gate
   at `state.write` that compares the operation kind with `import` can never
   do what its text says. The server refuses to save it, and the message names
   `apply`. At `change.planned` the kind `import` stays.

## Not decided here

A fact that shows the command which the client reported. It needs a request
from a user first. Such a fact would be a report of the client and no proof.

## Consequences

- A gate on `apply` also stops `pulumi import`. A person cannot allow one and
  deny the other at `state.write`.
- `pulumi stack import` does not change. It has its own route and the kind
  `state-import`.
- The guide of the gates says why an import shows as `apply`.
