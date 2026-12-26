# Edit config values through the API

Change a config value of a stack or a workspace with one request. The server writes
the change to git as one commit. It opens a pull request by default, so that a person
reads the change before it reaches the branch.

The value goes into git in plain text, and each reader of the repository can see it.
Put a secret into a profile, not into an edit.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

## Before you start

You need these things:

- A Git host connection with push access for the namespace. The GitHub App needs
  "Contents: Read and write" and "Pull requests: Read and write". See
  [Connect GitHub](connect-github.md).
- A runner pool for jobs in the namespace. No runner takes a write-back job, but the
  server starts no job in a namespace without such a pool.
- An [access token](access-tokens.md) of a person with `unit:write-back` and
  `job:read` on the unit. The role `admin` of the namespace has both. To save the
  settings, the person needs `unit:manage`. To name a connection in them for the first
  time, the person also needs `namespace:use-git-host-connection`.

Set these variables. `SERVER` has no final slash. Keep the token out of your shell
history.

```sh
api="${SERVER}/api/dustpan/v1/namespaces/${NAMESPACE}"
request() {
  printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- "$@"
}
```

## 1. Choose the files that an edit can change

An edit can change only the files that the settings of the unit name. When the
settings name none, this is the default file of the tool:

| Tool | Default file |
| --- | --- |
| OpenTofu | `<workspace>.auto.tfvars.json` |
| Pulumi | `Pulumi.<stack>.yaml` |

The path is relative to the directory of the code location. When the file is not in git yet,
the edit makes it. For a stack, the only file that an edit can change is the settings file of that stack.

List the units, and set `UNIT_ID` to the `unitID` of yours:

```sh
request "$api/units"
```

Read the settings. The answer has the `version` and the value of each field that the server
uses now:

```sh
request "$api/units/$UNIT_ID/settings"
```

Save the place of the code. Send the version that you read in `If-Match`. The body replaces
all settings of the unit, so keep the fields that you want to stay.

```sh
request -X PUT -H 'Content-Type: application/json' -H 'If-Match: "0"' \
  -d '{"codeLocation":{"connection":"<connection ID>","repository":"acme/infra","ref":"main","directory":"net"}}' \
  "$api/units/$UNIT_ID/settings"
```

To change other files, add `"writeBack":{"files":["net.auto.tfvars.json"]}`. The
[unit settings API](../reference/unit-settings-api.md) has all fields.

## 2. Send the edit

For a workspace, a key is the name of the variable:

```sh
request -H 'Content-Type: application/json' \
  -d '{"unit":{"tool":"opentofu","name":"net"},"operation":"apply",
       "edits":[{"path":"net.auto.tfvars.json","keys":{"size":"large"}}],
       "reason":"more memory"}' \
  "$api/jobs"
```

For a stack, `name` is `<project>/<stack>`, and a key is `<project>:<name>`:

```sh
request -H 'Content-Type: application/json' \
  -d '{"unit":{"tool":"pulumi","name":"net/prod"},"operation":"apply",
       "edits":[{"path":"Pulumi.prod.yaml","keys":{"net:size":"large"}}],
       "reason":"more memory"}' \
  "$api/jobs"
```

The value `null` deletes a key. One request can change more than one key and more than one
file, and it makes one commit.

The answer has the `id` of the job. Set `JOB_ID` to it. The field `notice` says that the
values go into git in plain text.

## 3. Approve the edit, if a gate asks for it

A job in the state `awaiting-approval` waits for a person. Read the old and the new values
before you approve:

```sh
request "$api/jobs/$JOB_ID/edits"
```

Each approver can read the edits. This route asks for no fresh sign-in, because it shows what
a person writes into Git in plain text and holds no stored secret. Each read writes an audit
entry. To approve, see [Jobs](jobs.md).

## 4. Merge the pull request

Read the job:

```sh
request "$api/jobs/$JOB_ID"
```

In the state `awaiting-state`, `delivery` has the commit and the address of the pull request.
Review the pull request in GitHub and merge it. A squash and a rebase are correct too. When
you close it with no merge, the job ends `rejected`.

After the merge, the job gets `delivery.mergedAt`. This needs the
[webhook](connect-github.md) of the GitHub App. A connection with a token gets no events, so
its job can show the old state until a server starts again or a maintenance ends. The
change in git is there all the same.

## 5. Apply the change

The merge changes the file and no resource. Check out the branch, read the plan, and apply:

```sh
git pull
tofu plan
tofu apply
```

For a stack, use `pulumi preview` and `pulumi up`. The plan shows the new value. The job ends
`succeeded` when the server gets the new state version.

The field `verification` of the job says if this state version came from a commit with your
edit. The OpenTofu CLI does not report its commit, so a job of a workspace is `unverified`.
See [the rules](../reference/jobs-api.md#the-verification-of-a-write-back).

## What the commit holds

The message names the unit, the files and the keys. It holds no value and no `reason`. The
last lines are trailers:

```text
Change the config of net

    "net.auto.tfvars.json"
      "size"

Dustpan-Job: job-ifn4lh2ilfiyhwu755qx
Co-authored-by: Ada Lovelace <1234567+ada@users.noreply.github.com>
```

- **The author.** GitHub names the account of the credential as the author: the app, or the
  owner of the token of a token connection. Use a GitHub App, or a separate bot account for a
  token. With the token of a person, GitHub shows that person as the author of the edits of
  everyone.
- **The person who sent the edit.** The line `Co-authored-by` names the person when
  they linked their GitHub account. It has the no-reply address of the account. Each reader of the
  repository can see this address. With no linked account, the message can say
  `Started by <name>.` in its place.
- **The job.** `Dustpan-Job` is the ID of the job.

## Push to the branch without a pull request

The option `direct-push` commits to the branch of the code location. No person reviews the
change in GitHub, so use an [approval rule](approval-rules.md) when a person must read it
first. Add this field to the settings of the unit:

```json
"writeBack": {"delivery": "direct-push"}
```

A start request cannot choose the delivery. A branch protection rule that refuses the app
makes the job fail.

A cancel cannot take back a commit that is on the branch. To undo it, send a new edit or
revert the commit.

## When it does not work

| What you see | Cause | What to do |
| --- | --- | --- |
| 409 `job.git-host-refused` at the start | The connection cannot read the repository or the branch | Check `codeLocation` in the settings and the permissions of the app |
| 429 `job.too-many-edits` | More than 5 starts in one minute with one connection | Wait one minute |
| `dispatched` with the wait reason `git-host-budget` | The job waits for its share of the calls to GitHub | Nothing. The server takes it again after the wait. |
| `failed`, and GitHub did not answer | The server tried each step 5 times | Send the edit again when GitHub answers |
| `failed` with the text "the result of the direct push is not known" | The answer of a direct push got lost | Search the branch for the trailer `Dustpan-Job` with the job ID before you send the edit again |
| `rejected` | A person closed the pull request, or merged it without the values of the edit | Read the `reason` of the job |
| `succeeded`, and `verification` is `pending` for more than one day | The server got no result, for example after a restore. `verificationReason` says what to look for. | Nothing waits for this job, so you do not need to cancel it. In the repository, make sure that the files at the commit that you applied have the values of your edit. Or make sure that this commit contains the merge commit of the pull request, or `delivery.commit` for a direct push. |

To stop a job before the merge, see [Cancel a job](job-cancel.md). The server then closes the
pull request and deletes its branch, but keeps a branch that has a commit of a person.

The [jobs API](../reference/jobs-api.md#edit-config-values) has each field and error.
