# Credential files for tool steps

This guide shows what a tool step gets from a profile, how to save a profile
with credential files, and what the launcher does today.

## What works today

A profile can hold `exports.files`. The server checks it when you save the
profile. The launcher writes the files and serves the helper socket for each
tool step. So today:

- A tool step gets the helper socket in its step directory. The variable
  `DUSTPAN_HELPER_SOCKET` names it. The helper of OpenTofu gets the job token
  of the step through the socket, and gets nothing for another host.
- A tool step of a job with a profile gets the files, the variables and the
  OpenTofu values of the profile. [Give a profile to the jobs of a
  workspace](profiles-in-jobs.md) shows each step.
- A tool step of an OpenTofu job gets the configuration file that names the
  helper, so OpenTofu asks the launcher for the token.
- A tool step of a Pulumi job gets a Pulumi home directory with the job token in
  its credentials file, and the URL of the server.

## What a tool step gets

A step of the role `tool` gets these things in its
own step directory. The directory is on the memory volume, has mode 0700 and
belongs to the step user:

| Path | What it is |
| --- | --- |
| `<step directory>/helper.sock` | The helper socket, mode 0600. The environment variable `DUSTPAN_HELPER_SOCKET` names it. |
| `<step directory>/tofu.tfrc` | The OpenTofu CLI configuration, mode 0600, for an OpenTofu job only. `TF_CLI_CONFIG_FILE` names it. It holds no token. |
| `<step directory>/run.tfvars` | The run variables of the job, mode 0600, for a step that runs `tofu plan` only. The argument `-var-file` names it. |
| `<step directory>/pulumi-home` | The Pulumi home directory, mode 0700, for a Pulumi job only. `PULUMI_HOME` names it. Its file `credentials.json`, mode 0600, holds the job token. |
| `<step directory>/profile.tfvars.json` | The values of `exports.opentofu`, mode 0600, for a step that takes them. The launcher adds `-var-file` with its path. |
| `<step directory>/profile/<file name>` | One credential file for each entry of `exports.files`, mode 0600. |

For each file, the launcher sets one variable to the path of the file. For
`KUBECONFIG`, the value is a list of one path. A step of another role, for
example a hook step, gets no socket, no `profile/` directory and no
`DUSTPAN_HELPER_SOCKET`.

The helper socket answers one request on each connection, only for the step
user. Another user, a request that is not valid, a request that is too slow
and a connection above the limit get no answer. The launcher counts each
refusal and sends the counts in the step end (see
[Runner API](../reference/runner-api.md)).

## Save a profile with credential files

```yaml
values:
  gcp:
    key: { $secret: example-key-json }
exports:
  files:
    gcp-key.json:
      variable: GOOGLE_APPLICATION_CREDENTIALS
      content: ${ values.gcp.key }
```

The schema is in [Profiles API](../reference/profiles-api.md#exports). A
save that breaks a rule answers 400. The message names the file, the key and
the value.

### Variables that you can use

`variable` must be one of these names. Each name holds only the path of a
credential file. The match is exact, in case and spelling.

| Name | What the tool reads from the path |
| --- | --- |
| `AWS_SHARED_CREDENTIALS_FILE` | the AWS shared credentials file |
| `AWS_WEB_IDENTITY_TOKEN_FILE` | an OAuth 2.0 access token or an OpenID Connect ID token |
| `GOOGLE_APPLICATION_CREDENTIALS` | a credential JSON file |
| `KUBECONFIG` | a kubeconfig file |
| `ARM_CLIENT_CERTIFICATE_PATH` | the client certificate of a service principal |
| `ARM_CLIENT_ID_FILE_PATH` | a file with the client ID |
| `ARM_CLIENT_SECRET_FILE_PATH` | a file with the client secret |
| `ARM_OIDC_TOKEN_FILE_PATH` | a file with an OpenID Connect ID token |

`LD_PRELOAD`, `AWS_CONFIG_FILE` and each variable that holds a credential
value are not on the list. The launcher checks the name again before it
writes a file.

### Limits

| Limit | Value |
| --- | --- |
| Files in a profile | 64 |
| Bytes of one file | 65,536 |
| Bytes of all files | 1,048,576 |
| File name | 1 to 63 characters of `a-z`, `0-9`, `.`, `_` and `-`. It starts with a letter or a digit. It has no `..` |

Two entries cannot name the same variable. `--secrets-dir` cannot hold a `:`,
because `:` separates the paths of `KUBECONFIG`. The launcher refuses a file
that breaks a limit before the step starts.

## Cloud credentials of the host

A tool can look for cloud credentials on the machine that runs the launcher. The
launcher stops two of these sources. You must close the others.

| Source | What happens |
| --- | --- |
| Environment variables of the launcher | A step never gets them. |
| Files in the home directory of the host user, for example `~/.aws` or `~/.config/gcloud` | `HOME` of a step is a new directory, so a tool does not look there. The launcher does not stop a step that names the path itself. |
| Other files that the step user can read | The launcher does not stop them. |
| The metadata service of the cloud, for example `169.254.169.254` | The launcher does not stop it. A tool with no credentials of its own can get the role of the machine from it. |

To close the other sources:

- Give the machine or the node no cloud role that a step must not have.
- Block the metadata service for the step user or for the pod. With Kubernetes,
  use an egress rule of a `NetworkPolicy`, and check that the network plugin of
  the cluster applies it to this address. On EC2, block also `fd00:ec2::254` if
  its IPv6 endpoint is on. If nothing on the machine needs the service, turn it
  off.
- Run the steps as a separate step user, and let this user read no credential
  file. Only a Firecracker or a gVisor coordinator can set a step user. See
  [Run the steps of a phase as a separate user](runner-step-user.md). With
  Kubernetes or the `process` sandbox, keep each credential file out of the pod
  or off the machine.

Do this also when a profile gives credentials to the unit. A command in a step
can ask the metadata service itself.

To check the result on an EC2 machine, run this command by hand as the user of
the steps, or in the pod. It must print `000`, which means that no answer came. `curl` then
ends with an error:

```sh
curl --silent --max-time 3 --output /dev/null --write-out '%{http_code}\n' \
  --request PUT --header 'X-aws-ec2-metadata-token-ttl-seconds: 60' \
  http://169.254.169.254/latest/api/token
```

## What to know before you use it

- A hook step runs as the same user as a tool step, with the same `HOME` and the
  same checkout. The launcher gives it no credential, but its commands can change
  what the next tool step runs: the code in the checkout, a provider in
  `.terraform.d/plugins`, a plugin in `.pulumi/plugins`, or a git hook that
  `.gitconfig` names. That code runs in the tool step and can read its
  credentials. So run only commands that you trust in a hook step.
- The masks are the whole content of a file and each line of its secret. A part of a
  line, for example a field that `jq` prints alone, is not masked in the step log.
- `profile:write` gives the right to run code in the tool steps of the
  attached units. A credential file can name a program: an AWS profile can
  set `credential_process`, a kubeconfig can set an `exec` plugin, and a
  Google credential configuration can name an executable source.
- A step that ends with no step end, for example at exit code 70 or after a
  crash, loses its denial counts.

## Errors

| Error | What it means | What to do |
| --- | --- | --- |
| 400 on a profile save, message names `exports.files` | A file name, a variable or a content is not valid. | Fix the named key. Save again. |
| `credential file is not valid` | The launcher refused a file name, a limit or a path. | Read the launcher log of the step. Fix the profile. |
| `the token has fewer than 16 characters, so the log cannot mask it` | The launcher refused the handoff token, the job token or the Git token. The text before it names the token. | Check that no proxy between the launcher and the server changes the answer. |
| `credential variable is not valid` | The variable is not on the list. | Use a name from the table. |
| `another OpenTofu credentials helper with the name dustpan is in the home of the steps` | An earlier step left the named file, and OpenTofu could start it in place of the launcher. | Remove the command that makes the file from the earlier step. |
| `the step user cannot run the launcher binary as the credentials helper` | The step user cannot reach the launcher binary at its path. | Give each directory of the path the search permission. |
| `the step user can replace the launcher binary` | The step user owns or can write the binary or a directory of its path. | Give the binary and its directories to another user, with no write permission for the step user. |
| `a tool step of Pulumi cannot set PULUMI_CREDENTIALS_PATH` | The CLI would read another credentials file. | Remove the variable from the step. |
| `a tool step of OpenTofu cannot set XDG_DATA_HOME` | OpenTofu would look for its helper in that directory too. | Remove the variable from the step. |
| `helper peer is not the step user` | A user other than the step user connected to the socket. | Read the entry `runner.helper.denied` in the audit log. |
