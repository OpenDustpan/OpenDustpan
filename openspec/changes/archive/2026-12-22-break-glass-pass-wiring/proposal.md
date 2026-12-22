---
version: 6
---

## Why

**Persona: site administrator.** A site administrator needs to let one named person write state when a gate is in error, with a record of who did it and why. Main has the pass logic in pkg/gate and the store of the passes. Main has no route that issues a pass, no action for it and no header that carries it, so no person can reach the pass. Owner ADR 373 decision 3 and ADR 230 decisions 2, 3 and 5 decide these shapes (updated 2026-12-19).

The user path this change must make work:

1. **API.** The person whose write a gate in error refused proves fresh authentication and asks for a break-glass pass with `POST /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}/break-glass` and a reason (ADR 230 decision 3). The server returns the ID of a pass that works once, for 15 minutes, for that person, unit and operation kind (ADR 224 decision 13).
2. **CLI.** The person sends the ID of the pass in the header X-Dustpan-Break-Glass-Pass on the next write. OpenTofu sends it with the `headers` setting of its HTTP backend.
3. **API.** The administrator reads the audit entry of the issue and of the use of the pass.
4. **Docs page.** A docs page explains the pass, the 15-minute limit, the single use and the audit entry.
5. **E2e.** The e2e step drives the real OpenTofu CLI through the HTTP backend: a gate in error refuses the write, the person gets a pass, and the write with the pass goes through once.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The pass is expired, used, unknown or for another unit. | The server answers 403 with an error code that says the pass is not valid. It writes no state and writes an audit entry. | `POST /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}/break-glass` for the new decision record |
| The caller holds no grant to issue a pass. | The server answers 403 in the shape of each other denied action and audits the denial. | `GET /api/dustpan/v1/me/grants` |

Evidence for the claims above:

- The package pkg/gate exists. Proof: The pack lists the path pkg/gate with exists true.
- Main has a TFE state write handler and Pulumi update-create routes. Proof: internal/api/tfe/state_write.go:253 (Handler.writeStateVersionCreate) and internal/api/pulumi/routes.go:310 (Handler.updateCreateRoutes).
- Main has an audit placement function and a grant check. Proof: internal/store/postgres/audit.go:283 (placeAuditEntry) and pkg/access/check.go:139 (Service.grantCheck).
- Owner ADR 373 decision 3 decides the store, the header and the proof. ADR 230 decisions 2, 3 and 5 decide the action, the route and the audit entry.

## What Changes

- Add the table of the passes to the baseline of each dialect (ADR 373 decision 3). A backup leaves it out and a restore empties it.
- Write the audit entry of the kind `override` of the issue and of the use of a pass, each in the transaction of its row (ADR 230 decision 5, ADR 373 decision 3).
- Check the grant `namespace:break-gate-error` where a pass is issued (ADR 230 decision 2). The action is in no built-in role.
- Read the header X-Dustpan-Break-Glass-Pass on the state write routes that a gate checks (ADR 373 decision 3).
- Ask for a fresh authentication of ADR 227 decision 1 at the issue (ADR 373 decision 3). The setting `freshAuthEnabled` does not turn it off (ADR 385 decision 5).
- Ask for the action `installation:break-gate-error` too when a final gate of the installation is in error (ADR 224 decision 13). The action is in no built-in role. The pass stores the answer, and the use checks it.
- Key a pass by the stable ID of the unit, not by its name (ADR 362).
- The decision record of a write that a pass lets through names the pass. A refused attempt names no pass.

Out of scope:

- The gate decision layer itself, which exists in pkg/gate.
- Changing the words of any owner-tagged decision.

Depends on:

- break-glass-gates-in-error
- `break-glass-gates-in-error` (the part before it in the split)

## Usability

Where the path still costs the person time or surprises them:

- The administrator needs one fresh proof and one request.
- Each error names the one command that helps.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The TFE state write handler exists. (`internal/api/tfe/state_write.go:253 (Handler.writeStateVersionCreate)`)
- The Pulumi update-create routes exist. (`internal/api/pulumi/routes.go:310 (Handler.updateCreateRoutes)`)
- The grant check exists. (`pkg/access/check.go:139 (Service.grantCheck)`)
- The audit placement function exists. (`internal/store/postgres/audit.go:283 (placeAuditEntry)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

The change touches no ADR. It implements these decisions:

- ADR 224 decision 13: the pass is for a gate in error only, one use, 15 minutes, one person, one unit and one operation kind. A final gate of the installation needs its own action.
- ADR 227 decision 1 and ADR 385 decision 5: a fresh authentication that no setting turns off. An access token gives none.
- ADR 230 decisions 2, 3 and 5: the two actions in no built-in role, the route and the audit entry of the kind `override`.
- ADR 362: the pass names its unit by the stable ID.
- ADR 373 decision 3: the row, the header and one transaction with the audit entry.

Two parts of the decisions are not in this change:

- ADR 224 decision 13 says that the break-glass review of ADR 142 holds for a pass. The review service has no kind for a pass, and no consumer uses it yet. The audit log is the record until then.
- ADR 224 lets a pass go through an engine that does not answer. The decision layer on main refuses that case. This change keeps the stricter rule.

## Open questions

none

Questions considered and answered:

- Which store place, route field and proof kind does the break-glass pass use? Owner ADR 373 decision 3 decides it: "A pass is a row of a new table, written with its audit entry in one transaction. A request header carries the ID of the pass on the routes that take one. A person gets a pass only after a fresh authentication of ADR 227 decision 1. A pass is for one use, and it ends after 15 minutes." The header is X-Dustpan-Break-Glass-Pass (PM decision, rule 16, a name only).

- Where do single use and expiry get checked? In the store transaction, so that a race cannot use a pass twice. This holds for any store the owner chooses.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
