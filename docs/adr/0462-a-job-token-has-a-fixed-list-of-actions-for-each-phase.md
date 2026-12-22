# 462. A job token has a fixed list of actions for each phase

Status: accepted · 2026-12-22. Records a decision of the lead on issue 5857

Changes:

- Changes ADR 100 decision 20: a job token does not get each action that its starter holds on the unit. It gets the actions of a fixed list for the phase of the job, and only when the starter holds them.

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
   | `job:read`, `job:read-logs`, `job:read-plans` | yes | yes | A step reads the jobs of its unit. |
   | `unit:encrypt` | no | yes | The Pulumi CLI encrypts the secrets that it writes. |

3. **Each other action is refused.** This includes access, principals, tokens,
   trust rules, approvals, gates, unit settings, sharing rules, tags, manual
   locks, delete, rename, move, forced writes, profiles, and the start or cancel
   of a job. A new action is refused until a change adds it to a list. A test
   reads the catalog of actions and fails for an action with no decision.
4. **More than one layer.** The services that write state, tags and locks refuse
   the same writes of a job token without help from the lists.
5. **A refusal.** The server answers 403 with a text that names the job token as
   the reason, and writes a denied audit entry with the job ID.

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
