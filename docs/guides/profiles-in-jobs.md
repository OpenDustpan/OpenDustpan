# Give a profile to the jobs of a workspace

This guide shows how to give config and secrets to the jobs of a workspace or a
stack through a [profile](../reference/profiles-api.md). Read [What to know
before you attach](#what-to-know-before-you-attach) first: an attachment gives the secrets to
the code of the workspace.

## Before you start

You need:

- a [runner pool](../reference/runner-api.md) with a runner of the same release
  as the server. An older runner takes no job from this server
- `profile:write` on the namespace, and `profile:attach` and `profile:open` on the
  profile
- `unit:manage` on the workspace
- `namespace:manage-runners` on the namespace, to protect a branch

When the assignment names a commit, the launcher gets the code before the first
step. See [The code of a job](../reference/launcher.md#the-code-of-a-job).

## 1. Write the exports

A job gets only what the profile exports:

```yaml
schemaVersion: 1
values:
  region: eu-west-1
  db:
    password: { $secret: example-password }
  gcp:
    key: { $secret: example-key-json }
exports:
  variables:
    AWS_REGION: ${ values.region }
  files:
    gcp-key.json:
      variable: GOOGLE_APPLICATION_CREDENTIALS
      content: ${ values.gcp.key }
  opentofu:
    region: ${ values.region }
    db_password: ${ values.db.password }
```

| Export | What a tool step gets |
| --- | --- |
| `variables` | An environment variable for each entry. It cannot hold a secret |
| `files` | A file for each entry, and a variable with the path of the file. See [Credential files for tool steps](launcher-credentials.md) |
| `opentofu` | A value for each variable of the OpenTofu configuration with this name. It can hold a secret. A stack does not get it |

Save the document with `POST /profiles`.

The launcher writes the values of `opentofu` to a file in the directory of the
step, and adds `-var-file` to `tofu plan`, `tofu refresh`, `tofu destroy` and
`tofu apply`. The file goes away when the step ends. `tofu init` does not get it,
and an apply of a saved plan does not get it, because the plan holds the values.

- Declare each name as a `variable` in the configuration. OpenTofu shows a
  warning for a value with no variable.
- Mark the variable of a secret as `sensitive = true`. Then OpenTofu hides
  each argument that the code makes from it, also an old value and a changed form.
- A `-var` or a `-var-file` in the arguments of the step wins over the profile.
- A step that puts a flag before the command, for example `tofu -chdir=net plan`,
  does not get the file. The step log then has the line `the profile has values for
  OpenTofu, and this step does not take them`.

### Secrets for a plan or an apply

`$access` on a secret says which phase gets it. A plan gets no secret with `write`, and an
apply gets none with `read`:

```yaml
values:
  gcp:
    plan_key: { $secret: example-read-key, $access: read }
    apply_key: { $secret: example-write-key, $access: write }
```

Use `$access` for a secret in `files`, for example the login of a cloud provider. The job
does not get a file that needs a secret of the other phase. The log of the step names the
file, and so does the audit entry of the open, in `withheld`.

A variable in `opentofu` cannot need a secret with `$access`, and the start of the job
fails. `tofu plan` writes the variables to the saved plan, and the apply takes them from
there. So the apply would get the secret of the plan too.
The server refuses each OpenTofu job for this reason, also a job that only plans. This rule
is strict on purpose: a saved plan with the secret must not exist. The error names the
variable, the secret and the profile. Remove `$access` from the secret, or export the secret
in `files`.

Do not read an exported file in the configuration, for example with `file()`. The saved
plan then holds the secret, and the log of the apply does not hide it.

## 2. Set the code of the workspace

The jobs give the secrets only to reviewed code. So:

1. Put the repository and the branch in the [settings of the
   workspace](../reference/unit-settings-api.md).
2. Put the branch in `protectedBranches` of the [source
   filter](../reference/source-filter-api.md) of the namespace. Protect the branch
   on the Git host too: the server does not read the rules of the Git host.

## 3. Attach the profile

Send `POST /profile-attachments` with the ID of the profile and of the workspace, as a
user or a service account:

```json
{
  "profile": "prf-7c1",
  "object": {"kind": "unit", "id": "ws-4f2k9"},
  "position": 1,
  "reason": "database of the network workspace"
}
```

You are now the authority of the attachment. Each job opens the profile with your
grants, so a job stops when you lose them. For a long-lived attachment, use a
service account.

## 4. Start a job and check it

[Start a plan](../reference/jobs-api.md#start-a-job-of-a-workspace-with-a-profile).
The answer lists the `profiles` of the job with their revisions. The log of each
tool step names them too:

```text
dustpan-launcher: the step uses revision 3 of profile "network/prod"
```

A job keeps the revisions that it had at its start. When you save the profile, the
next job uses the new revision.

The audit log has an entry for each open, with the job, the phase and the step.

## What to know before you attach

- **The code can read each value.** A person who can merge to the protected branch can
  read the secrets. A person with `unit:define-steps` can change the commands of the
  steps, and can read them too.
- **An attachment on a namespace or a collection covers each unit in it**, also a unit
  that somebody makes later. A plan of a branch that is not protected gets 409 in each of
  these units. Prefer an attachment on one workspace.
- **A person who can make a unit in a collection reaches its profiles.** They can set the
  first repository of a unit there. Read the repository of each unit before you attach a
  profile to a collection, read them again after it, and read the repository of a unit
  before you move it into the collection.
- **A person with `namespace:manage-runners` can protect a branch**, and so can give the
  secrets to its code.
- **Another repository or connection needs an approval.** See [the code location of a
  unit with a profile](../reference/unit-settings-api.md#the-code-location-of-a-unit-with-a-profile).
  The server compares the path of a repository, not its ID. After you rename a repository,
  change the settings at once: somebody could make a repository with the old path.
- **The log hides exact secrets.** It hides the text of a secret, each of its lines, and
  its base64 and JSON forms. It hides the same for a text that a profile expression makes
  from a secret. It does not hide a part of a line or a text that your code makes from the
  secret, for example a hash. Do not print them. The log hides the whole result of an
  expression, not a part of it. So write other text outside the expression:
  `pw=${ upper(values.k) }` hides the secret when the tool prints only that part, and
  `${ "pw=" + upper(values.k) }` does not.
- **The plan summary masks each value that holds a secret that the step got**, also when the
  code does not mark the variable. It still shows that the value changes. The
  launcher marks the values before it uploads the plan. It looks for the same texts as
  the log does.
  - A person with `job:read-plans` and `unit:read-secrets` can reveal the masked values.
  - A secret in the key of a map hides the whole map. A secret in the address of a resource
    shows as `[masked]`.
  - It does not find a changed form of a secret, for example a hash that the code makes.
  - It does not find a secret that the step did not get. For example, the state can hold
    the secret of an older revision, and the plan shows it as the old value. Mark the
    variable as `sensitive = true` before you apply it the first time. The plan then
    hides the arguments that the code makes from it. A provider can return the value in
    another attribute with no mark. The step log can then show an old value, and the plan
    summary can show a text that contains it. So revoke the old secret after a rotation.
  - A phase fails when the launcher cannot mark its plan. This is so for a readable plan
    above 64 MiB, and for steps that write `plan-display` to a file.
- **The state can hold a secret.** OpenTofu writes a secret that a resource uses to the
  state as plain text, with or without `sensitive`.
- **An expression can use up the places for hidden texts.** A text with a quote, a
  backslash or a line break that an expression makes from a secret counts for each value
  that the expression feeds, also when the job does not get that text. An open with too
  many such texts fails with `profile limit reached`. Make fewer texts from secrets.
- **A log cannot hide a text of 1 to 3 bytes.** The server refuses an export with such a
  secret, or with such a text that an expression makes from a secret.
- **The logs of later steps hide the secrets too**, for example when a hook prints the plan.
  A step before the first tool step of a phase does not hide them. After a restart of the
  launcher, a hook step after a tool step fails.
- **A drift check follows the same rules** as a plan.

## Errors

| Error | What to do |
| --- | --- |
| 409 `job.secrets-withheld` at the start | Start from the protected branch and the repository of the workspace. The message names what differs |
| 409 `job.secrets-withheld`, `nobody approved this code location` | A person with `profile:attach` and `profile:open` saves the settings of the workspace and names the connection |
| 403 `profile.attachment-authority` | The authority lost a grant or is disabled. Send `POST /profile-attachments/{attachment}/reauthorize` |
| 403 `job.gate-enforced` | A gate at `profile.open` covers the workspace. A job cannot pass this gate in this release |
| `profile-refused` in the reason of a failed step | A rule changed after the start, for example a retracted revision or a lost grant. Fix it and start a new job |
| 503 `profile.unfinished` at the start | An expression reached its time limit of 50 ms. Start the job again. If the error stays, make the expression simpler |
| `the profile and the step <step> set the variable <name>` | Remove the variable from the step or from the profile |
| `the server did not open the profiles of the job` | The server and the runner do not have the same release. Update both and start a new job |
| `the launcher restarted after a step with a profile` | Start a new job |
| `the launcher cannot hide the secrets of the profile in output "plan-display"`, with `more than 64 MiB` | Put fewer resources in one workspace. The readable plan with its marks has at most 64 MiB, and an address at most 4,096 bytes |
| The same reason with `it is not a plan of "tofu show -json"` | Remove the text that the program writes before or after the plan, or remove the output `plan-display` from the steps |
| The same reason with `of this tool` | Remove the output `plan-display` from the steps. The launcher cannot mark the plan of a stack yet |
| `output "plan-display" is a file` | Remove the output `plan-display` from the steps of the workspace. The job then has no plan summary |
| The job stays `queued` | The runner is older than the server. Update the runner |

## Stop the use of a profile

Send `DELETE /profile-attachments/{attachment}` with `If-Match`. The next job starts
without the profile. To stop a job that runs, cancel it. Then change the secret at its
source: code that ran had the secret.
