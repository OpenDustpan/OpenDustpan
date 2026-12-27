---
version: 6
---

## Why

**Persona: site administrator.** A site administrator needs to let one named person write state when a gate is in error, with a record of who did it and why. The pkg/gate decision layer holds the pass logic. Main has no store, no audit writer, no grant check point, no route field and no proof kind for it. Owner ADR 373 decision 3 and ADR 230 decisions 2, 3 and 5 decide these shapes (updated 2026-12-19).

The user path this change must make work:

1. **API.** The person whose write a gate in error refused proves fresh authentication and asks for a break-glass pass with `POST /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}/break-glass` and a reason (ADR 230 decision 3). The server returns a pass that works once, for 15 minutes, for that person, unit and operation kind (ADR 224 decision 13).
2. **CLI.** The person sends the ID of the pass in the header X-Dustpan-Break-Glass-Pass on the next write. OpenTofu sends it with the `headers` setting of its HTTP backend.
3. **API.** The administrator reads the audit entry of the issue and of the use of the pass.
4. **Docs page.** A docs page explains the pass, the 15-minute limit, the single use and the audit entry.
5. **E2e.** The e2e step drives the real OpenTofu CLI through the HTTP backend: a gate in error refuses the write, the person gets a pass, and the write with the pass goes through once.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The pass is expired, used, unknown or for another unit. | The server answers 403 with an error code that says the pass is not valid. It writes no state and writes an audit entry. | `GET /api/audit/entries` |
| The caller holds no grant to issue a pass. | The server answers 403 and names the missing action. | `GET /api/dustpan/v1/me/grants` |

Evidence for the claims above:

- The package pkg/gate exists. Proof: The pack lists the path pkg/gate with exists true.
- Main has a TFE state write handler and Pulumi update-create routes. Proof: internal/api/tfe/state_write.go:253 (Handler.writeStateVersionCreate) and internal/api/pulumi/routes.go:310 (Handler.updateCreateRoutes).
- Main has an audit placement function and a grant check. Proof: internal/store/postgres/audit.go:283 (placeAuditEntry) and pkg/access/check.go:139 (Service.grantCheck).
- No ADR decides the store, the route field or the proof kind. Proof: The pack lists no ADR for this item, and the roadmap step says no ADR decides these shapes.

## What Changes

- Add the table of the passes to the baseline of each dialect (ADR 373 decision 3). A backup leaves it out and a restore empties it.
- Write the audit entry of the kind `override` of the issue and of the use of a pass, each in the transaction of its row (ADR 230 decision 5, ADR 373 decision 3).
- Check the grant `namespace:break-gate-error` where a pass is issued (ADR 230 decision 2). The action is in no built-in role.
- Read the header X-Dustpan-Break-Glass-Pass on the state write routes of the three tool APIs (ADR 373 decision 3).
- Give a final gate of the installation its own action `installation:break-gate-error`, at the issue and at the use (ADR 224 decision 13, ADR 230 decision 2).
- Name the person and the unit by their stable IDs in the decision record, so that a pass is never for a new person or unit with an old name.
- Ask for a fresh authentication of ADR 227 decision 1 at the issue (ADR 373 decision 3).
- The decision record of a write that a pass lets through names the pass. A refused attempt names no pass.

Out of scope:

- The gate decision layer itself, which exists in pkg/gate.
- The header on the restore and the purge of the inventory API. It needs a header parameter in the API description and in the client generators, so it is the next change.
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

- **ADR 224 decision 13, ADR 230 decisions 2, 3 and 5, ADR 373 decision 3 (owner-tagged).** The change builds them as they are. No conflict.
- **ADR 227 decision 1.** The issue asks for a fresh authentication of the console session. No conflict.
- **ADR 385 decision 5 (owner-tagged).** The proof of a break-glass pass does not depend on the setting `freshAuthEnabled`, so the issue always asks for a fresh sign-in. No conflict.
- **ADR 250 (owner-tagged).** The handler, the service and the store each refuse alone. Each guard has a removal test. No conflict.

## Open questions

none

Questions considered and answered:

- Which store place, route field and proof kind does the break-glass pass use? Owner ADR 373 decision 3 decides it: "A pass is a row of a new table, written with its audit entry in one transaction. A request header carries the ID of the pass on the routes that take one. A person gets a pass only after a fresh authentication of ADR 227 decision 1. A pass is for one use, and it ends after 15 minutes." The header is X-Dustpan-Break-Glass-Pass (PM decision, rule 16, a name only).

- Where do single use and expiry get checked? In the store transaction, so that a race cannot use a pass twice. This holds for any store the owner chooses.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
