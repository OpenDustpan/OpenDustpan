---
version: 1
---

## Why

**Persona: namespace administrator.** A person with the built-in role `admin` follows the guide `docs/guides/publish-a-blueprint.md` and gets a refusal on each step. No role holds `blueprint:read`, `blueprint:publish` or `blueprint:retire`, and a custom role with one of them is refused with an unknown action.

**Persona: operator.** A person with the role `installation-operator` or `site-administrator` follows `docs/guides/agent-connection.md` and gets `403`. No role holds `server:manage-agent`.

Only the bootstrap token can use these routes.

Issue: #3049.

### Evidence

A prototype of the new route test ran on main at d169eae. It reads each route of each adapter. It found 13 routes with 4 actions that no role of a person holds, and no other route:

| Action | Routes |
| --- | --- |
| `server:manage-agent` | `GET` and `DELETE /api/agent/connection`, `GET /api/agent/formats`, `GET` and `POST /api/agent/secrets`, `PUT` and `DELETE /api/agent/secrets/{ref}` |
| `blueprint:read` | `GET /api/dustpan/v1/self-service/blueprints/{namespace}`, `GET .../{blueprint}/draft`, `GET .../{blueprint}/versions/{version}` |
| `blueprint:publish` | `PUT .../{blueprint}/draft`, `POST .../{blueprint}/versions` |
| `blueprint:retire` | `POST .../{blueprint}/versions/{version}/retire` |

Three more actions of served routes are in no role on purpose: `runner:join`, `runner:claim` and `server:offer-first-administrator`.

## What Changes

- Put `blueprint:read`, `blueprint:publish` and `blueprint:retire` in the data family. `admin`, `account-administrator` and `site-administrator` hold them. A custom role can hold them.
- Give `blueprint:read` to each built-in role with `unit:read`, with the rule that gives `changeorder:read` today.
- Put `server:manage-agent` in the operator family. `installation-operator` and `site-administrator` hold it. The action becomes a sensitive action, so a group that holds it is protected.
- Add a route test. For each action that a served route declares, one of these must be true: a built-in role of a person holds it, each signed-in principal has it, or one table gives a written reason. A stale entry of the table fails too.
- Update the guides and the reference.

A stored custom role does not get `blueprint:read`. If such a role was made to give and take away `viewer`, its holder gets `403` for both after the upgrade. The remedy is to add `blueprint:read` to the custom role. The guide says so.

Out of scope: an action that no served route declares. It stays on the unclassified table of `pkg/access/access_test.go` until its routes land.

## Usability

- The guides name the role that a person needs, so the first request works.
- `GET /api/server/roles` lists the actions of each built-in role.

## ADR check

- ADR 117 decision 3: "Each built-in role with `unit:read` gets `catalog:read` and `blueprint:read`", and `blueprint:publish` and `blueprint:retire` "are in no built-in role except the administrator of the namespace". Not owner-tagged. ADR 210, 213, 222, 230 and 286 change other parts. This change follows the decision.
- ADR 216 (owner) decision 3: `installation:manage-agent` is for the model connection of the installation. Decision 17: "`installation-operator` holds the operator actions of decisions 3 and 4. `site-administrator` holds both". ADR 273, 393 and 407 change other decisions. This change follows it.
- ADR 122 decision 15 names only `site-administrator` for `server:manage-agent`. ADR 216 is later and owner-tagged, so its decision 17 applies.
- ADR 138 decision 1: only a join token holds `runner:join`. The two runner actions stay in no role.

No conflict with an owner-tagged ADR.

## Open questions

none

- Which roles read, publish and retire a blueprint: ADR 117 decision 3 answers it.
- Which roles manage the model connection: ADR 216 decisions 3 and 17 answer it.
- Whether a person can hold a runner action: ADR 138 decision 1 answers it.
