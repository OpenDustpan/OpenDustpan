# The planner role

`planner` is a built-in role. It lets a person or a service principal see a
plan, and it does not let them change anything. Give it to a person who must
check a change before someone else applies it.

## What the role holds

The role holds each action of `viewer`, and four more:

| Action | What it allows |
| --- | --- |
| `unit:run-plan` | Start a runner job that only plans. |
| `job:read-plans` | Read the stored plans of jobs, with the values that the tool marks as sensitive masked. |
| `job:read-logs` | Read the step logs of jobs. |
| `changeorder:author` | Create and close a change order. Each built-in role with `unit:run-plan` holds it. |

## What the role does not hold

The role does not hold these actions:

- `unit:run-apply`, `unit:run-destroy` and `unit:write-back`. A planner cannot
  apply, destroy or commit.
- `job:approve` and `job:cancel`. A planner cannot approve or cancel a job.
- `unit:read-secrets`. A planner cannot read a secret value, and the plan
  stays masked.
- `unit:write`, `unit:encrypt`, `unit:decrypt` and `unit:set-context`.

## If you revoke the grant after a plan enters the queue

The job stays in the queue. The server can still send it to a runner when
the other checks pass. To stop the job, a person with `job:cancel` must
cancel it.

The server checks access again before it sends a page of the masked plan.
If the person still has `job:read` through another grant but loses
`job:read-plans`, the server answers 403 with `access.denied`. Without
`job:read`, the server answers 404 for the job and its plan.

## Pulumi jobs

A plan job for a stack runs `pulumi preview`. A planner
reads the preview through the step log with `job:read-logs`.

## Secrets in a plan job

The role limits what the planner can read and change. It does not limit what
the plan job reads. In this version, a plan job that a planner starts gets the
secrets of its unit, as a plan job of any other person does. The code of the
plan runs with those secrets, also when it comes from a branch that is not
protected.

Thus, give the role only to a person whose code you let run with the secrets
of the unit. A setting that keeps the secrets from a plan job of code that is
not trusted is not available yet.

## The limit of the role on a workstation

The role limits what the server runs and records. It does not limit what a
person does on their own computer. A planner who runs `tofu plan` or
`pulumi preview` on a workstation reads state with the state actions that
`viewer` gives. That plan is not a job, and the server keeps no record of it.

A person who also holds cloud credentials can change the cloud from a
workstation. The role does not prevent that. To limit it, do not give cloud
credentials to a planner.

## Refused actions

A planner reads state with secret values masked. A planner cannot pull the
full OpenTofu state: the download answers plain secret values, so it needs
`unit:read-secrets`, which the role does not hold. Each write and each
secret reveal answers 403 with the error code `access.denied`. The server
records each refusal.

- `pulumi up` or `pulumi destroy` as planner is refused.
- `tofu apply` or `tofu destroy` as planner is refused. The server answers
  403 with the error code `access.denied`. The command exits non-zero and
  prints the refusal text, `access.denied` or `forbidden`.
- A read of the plain text of a secret value as planner is refused.

## Give the role

Make a grant with the role `planner` on the installation, a namespace, a
collection or a unit. The role holds only data actions, so a grant below the
installation is accepted and answers 201. The person can then plan and read the
logs of the units under that object only. The 400 answer "which only a grant on
the installation can give" is for a role that holds an action of another family,
for example `site-administrator`.
The grant is a stored record. You can list it, audit it and revoke it like
each other grant. `GET /api/server/roles` lists the role with its actions.
