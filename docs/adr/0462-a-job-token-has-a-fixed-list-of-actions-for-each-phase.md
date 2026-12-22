# 462. A job token has a fixed list of actions for each phase

Status: accepted · 2026-12-22. Decided by the project owner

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

The question to the project owner was: "Limit a job to a short, fixed list of
permissions, even if an admin started it?" The answer on 2026-12-22 was: "Sure, but
keep the OpenDustpan provider's UX in mind when designing this." Decisions 4, 8 and 9
come from this condition.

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
   locks, delete, rename, move, forced writes, and the start or cancel of a job. It
   also includes each change of a profile, and the logs and the plans of jobs. A new
   action is refused until a change adds it to a list. A test reads the catalog of
   actions and fails for an action with no decision.
4. **The profiles of the job.** A job opens the profiles that its spec fixed, at the
   revisions that the spec fixed, in both phases. This is the job open of ADR 203
   decision 4, ADR 209 decisions 4 and 5, and ADR 451. The plan opens with the access
   `read`, and the apply with `write`. The attachments decide, so this open is not on
   the list of decision 2, and the starter needs no `profile:open`. The server checks
   the attachment authority at each open. A job token opens no other profile and no
   other revision. It reads only a session that the same job opened. It lists no
   profile, and reads no revision, no difference, no tag and no settings.
5. **A list of routes.** One action can open many routes, for example `unit:read`.
   So a job token reaches only the routes that its tool uses, the claim routes, the
   shared outputs of ADR 213 and the document of its own job. A new route is closed
   until a change adds it to the list. These routes serve decision 4:

   | Route | Caller |
   |---|---|
   | `POST /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}/open` | The OpenDustpan provider |
   | `GET /api/dustpan/v1/namespaces/{namespace}/profile-sessions/{session}` | The OpenDustpan provider |
   | `POST /api/esc/environments/{org}/yaml/open` | The Pulumi CLI |
   | `GET /api/esc/environments/{org}/yaml/open/{id}` | The Pulumi CLI |

   The change that builds the job open adds the first two. The change that builds the
   paths of the Pulumi CLI adds the other two. The provider needs no other route to
   read a profile.
6. **Only its own work.** A job acts only on what it started itself: its claim, its
   lock, its update lease and its upload. It never restores an older state version.
   It never starts or cancels an update of another job or of a person.
7. **More than one layer.** The services that write state, tags, locks and access
   refuse the same writes of a job token without help from the lists.
8. **The job token never manages OpenDustpan.** A team can manage namespaces, grants,
   pools and other objects with the OpenDustpan provider in a job. The provider then
   uses a separate short-lived credential of a service principal, and the stored grants
   of that principal decide. The plan gets a principal that reads, and the apply gets
   one that writes. Nobody copies a long-lived token. A separate ADR decides which credential this is.
9. **A refusal that a person can act on.** The server answers 403 and writes a denied
   audit entry with the job ID. The text has three parts: the action, the fact that the
   job token lacks it (and not the person), and one next step. The OpenDustpan provider
   and the CLIs show this text, not only the number 403. A request for an object that
   the token must not know about gets 404.

   ```text
   job token may not do the action unit:manage-access in the current phase of the job.
   It has a short list of actions, not the rights of the person who started the job.
   Do this outside the job with your own access token.
   ```

## Example: read a profile in a job

This example needs the job open of decision 4 and the provider of ADR 209. The code
has neither yet: the profile service refuses each open with a job token.

The unit `payments/prod` attaches the profile `payments/aws-prod`. The module has:

```hcl
provider "opendustpan" {}

ephemeral "opendustpan_profile" "prod" {
  profile = "payments/aws-prod"
}
```

The provider block is empty. The launcher gives the job token to the provider through
the credentials helper. The plan opens the profile with the access `read`, and the
apply opens it again with `write`. When the unit does not attach the profile, the open
fails, and the error names the attachment to make.

The second example, how to manage OpenDustpan from a job, comes with the ADR that
decides the credential of decision 8.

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
- The code of a plan can read each value that the profiles of its spec give for the
  access `read`. ADR 203 decision 4 says this too. An administrator who starts the plan
  does not change it: the attachments decide.
- The guide pages for the two examples come with the changes that build them.
