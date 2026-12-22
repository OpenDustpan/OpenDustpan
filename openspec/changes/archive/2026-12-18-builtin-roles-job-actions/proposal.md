---
version: 1
---

## Why

**Persona: namespace administrator.** A person with the built-in role `admin` on a namespace gets 403 on the start of an apply job, a destroy job and a write-back job. A custom role with `unit:run-apply` is refused with `400 unknown action`. The family table of `pkg/access` does not classify `unit:run-apply`, `unit:run-destroy`, `unit:write-back` and `server:manage-audit`, so no stored role holds them, and only the bootstrap token passes them. The built-in roles are also not the chain that ADR 373 decision 1 gives: `viewer` has no `job:read`, and `writer` and `maintainer` do not hold the actions of `planner`.

Issues: #3716, #2174, #3049.

## What Changes

- Classify `unit:run-apply`, `unit:run-destroy` and `unit:write-back` in the data family. They are actions on a unit, and the jobs API declares them (ADR 103 decision 8). So `admin`, `account-administrator` and `site-administrator` hold them, and a custom role can hold them.
- Classify `server:manage-audit` in the operator family. It changes the audit checkpoints of the installation (ADR 216 decision 3: the installation sinks and checkpoints are an operator action). So `installation-operator` and `site-administrator` hold it.
- Make the built-in roles the chain of ADR 373 decision 1: `viewer` holds `job:read`; `planner` holds the actions of `viewer`, `unit:run-plan`, `job:read-plans` and `job:read-logs`; `writer` holds the actions of `planner`; `maintainer` holds the actions of `writer`, `unit:define-steps` and `namespace:manage-runners`; `admin` holds every data action.
- `runner:join` and `runner:claim` stay in no family. ADR 138 decision 1 says that only a join token holds `runner:join`, and `runner:claim` covers the requests of a runner key and of a job session. No role of a person holds them.
- Update the role table in `docs/guides/roles-and-grants.md`.

Out of scope: the blueprint actions (`blueprint:read`, `blueprint:publish`, `blueprint:retire`). The binary serves no route of the self-service API, so they stay unclassified until that API is wired. No new route, error code or schema change.

## Usability

- A namespace administrator reads the role table of the roles guide and sees which role starts an apply job, without a test request.
- `GET /api/server/roles` lists the new actions of each built-in role.

## ADR check

- ADR 373 decision 1 (owner): the job actions in the built-in roles. This change makes the code match it.
- ADR 103 decision 8: the job start actions are actions on a unit. ADR 216 decision 17: `admin` holds each namespace action. The data family gives them to `admin`.
- ADR 216 decision 3: `installation:manage-audit` (here `server:manage-audit`) is an operator action for the installation.
- ADR 138 decisions 1 and 2: the runner actions are held by a join token, a runner key or a job session only.

No conflict with an owner-tagged ADR.

## Open questions

none
