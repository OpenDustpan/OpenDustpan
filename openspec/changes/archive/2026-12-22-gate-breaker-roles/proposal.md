---
version: 1
---

## Why

**Persona: site administrator.** With `freshAuthEnabled` on, nobody can make the first grant of the break-glass pass. A person can give only the actions that the person holds, and no built-in role holds the two actions. The server refuses the bootstrap token, because a token has no fresh sign-in.

A site administrator also cannot take the right away. The revoke of the grant and the disable of its holder run the same check.

Issue: #5967.

### Evidence

A test of the access service ran before the change. The bootstrap administrator gave a person a custom role with `namespace:break-gate-error`. The grant, the revoke and the check before a disable by a site administrator each answered "grant gives more than the granter holds".

## What Changes

- Add the built-in roles `gate-breaker` and `installation-gate-breaker`, with one action each.
- Add the action `installation:grant-gate-breaker` to the administration family. Of the built-in roles, only `site-administrator` holds it. The shared check of a grant, a revoke, a role change and a change of a principal or a group accepts the two break-glass actions from its holder.
- Let a holder of the new action change the identity provider trust of a group that holds the two actions.
- Name the added and removed actions in the audit entry of a role update.
- Mark a self-grant in the audit entry, and show `selfGranted` in the access review.
- Change the guide of the break-glass pass: a site administrator makes the first grant, also with the setting on.

## Usability

- A person follows one command of the guide to give the right, and one to take it away.
- `GET /api/server/roles` lists the two roles, and the action that gives them.

## ADR check

- ADR 230 decision 2 says "The two break-glass actions are in no built-in role." That part has no owner tag. ADR 468 changes it.
- ADR 224 decision 13 (owner) needs the two actions for a pass. This change keeps it.
- ADR 373 decision 3 (owner) needs a fresh authentication for a pass. This change keeps it.
- ADR 385 decision 2 (owner) decides the fresh step of a grant. This change keeps it.
- ADR 70 decision 2 says "A site administrator holds every action, so the check always passes for it." This is a reason and not the rule of the decision. ADR 230 decision 2 already made it untrue for these two actions. ADR 468 records the effect.
- ADR 216 decision 17 gives the administrator roles their families. ADR 230 already keeps the two actions out of them.

No conflict with an owner-tagged ADR.

## Open questions

none

- Which roles hold the actions, who gives them and whether a self-grant is allowed: ADR 468 answers it.
