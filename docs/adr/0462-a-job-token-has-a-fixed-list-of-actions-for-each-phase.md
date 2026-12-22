# 462. A job token has a fixed list of actions for each phase

Status: proposed · 2026-12-22. The project owner did not decide yet

Changes:

- Changes ADR 100 decision 20: a job token does not get each action that its starter holds on the unit. It gets the actions of a fixed list for the phase of the job, on a fixed list of routes. The starter must hold these actions too.

## Context

ADR 100 decision 20 makes the job token an access token of the principal that
started the job, limited to the unit of the job. A step of a plan runs code of
the unit before a person approves a change. When an administrator started the
plan, that code could do on the unit all that the administrator can do.

A test through HTTP showed the effect. A runner got the job token of a plan that
an administrator of the namespace started. With this token, it gave the role
`admin` on the unit to another principal. The grant named the administrator as
its creator, had no expiry, and stayed after the job ended.

## Decision

1. **An allowlist.** The server holds one list of actions for a phase that did
   not pass the apply decision, and one for a phase that did. A job token gets an
   action on the unit of its job only when the list of its phase holds the action
   and the starter holds it too. An unknown phase gets nothing.
2. **The lists.**

   | Action | Plan | Apply | Reason |
   |---|---|---|---|
   | `unit:read` | yes | yes | The tool finds its stack or workspace. |
   | `unit:read-outputs`, `unit:read-secrets` | yes | yes | The tool reads the state and the outputs. |
   | `unit:decrypt` | yes | yes | A plan reads the secrets of its own unit. |
   | `unit:write` | lock only | yes | A plan takes and releases its own lock or update lease. An apply writes state. |
   | `unit:claim-register` | yes | yes | A job registers the apply claim of a plan before the apply phase opens. |
   | `job:read` | own job only | own job only | A step reads the state of its job. The answer names no person. |
   | `unit:encrypt` | no | yes | The Pulumi CLI encrypts the secrets that it writes. |

3. **Each other action is refused.** This includes access, principals, tokens,
   trust rules, approvals, gates, unit settings, sharing rules, tags, manual
   locks, delete, rename, move, forced writes, profiles, and the start or cancel
   of a job. It also includes the logs and the plans of jobs. A new action is refused until a change adds it to a list. A test
   reads the catalog of actions and fails for an action with no decision.
4. **A list of routes.** One action can open many routes, for example `unit:read`.
   So a job token reaches only the routes that its tool uses, the claim routes, the
   shared outputs of ADR 213 and the document of its own job. A new route is closed
   until a change adds it to the list.
5. **Only its own work.** A job acts only on what it started itself: its claim, its
   lock, its update lease and its upload. It never restores an older state version.
   It never starts or cancels an update of another job or of a person.
6. **More than one layer.** The services that write state, tags, locks and access
   refuse the same writes of a job token without help from the lists.
7. **A refusal.** The server answers 403 with a text that names the job token as
   the reason, and writes a denied audit entry with the job ID. A request for an
   object that the token must not know about gets 404.

## Consequences

- The rules for the outputs of another unit do not change (ADR 213 decision 1,
  ADR 273 decision 5). ADR 304 and ADR 428 keep their own limits for a discovery
  job and for the start-up reads of OpenTofu.
- The action `job:write-cost` of ADR 144 is not in the code yet. The change that
  adds it also adds it to a list.
- A person who can join a runner to a pool still gets the job tokens of that
  pool. This decision limits what such a token can do. Issue 5857 holds the
  question of who can join a runner.
- `unit:read-secrets` stays in the plan list, so a step of a plan can still read
  the state of its unit.
