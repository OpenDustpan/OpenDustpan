# Terragrunt with OpenDustpan

OpenDustpan works with Terragrunt as the backend of OpenTofu. Each
Terragrunt unit talks to its own workspace through the TFE-compatible API,
with its own lock, its own state versions and its own history. There is no
wrapper and no change order on this path.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

Profiles and blueprints stay the recommended path for new setups. See
[Why profiles and blueprints stay the recommended path](../explanation/profiles-and-blueprints.md).

## Run Terragrunt locally

You need OpenTofu, Terragrunt, and a running server with a namespace.

- OpenTofu: the tests of this project run 1.10.10, 1.11.14 and 1.12.12.
  Install a release from the [OpenTofu install guide](https://opentofu.org/docs/intro/install/).
- Terragrunt: the tests of this project run 1.2.1. Install a release from the
  [Terragrunt install guide](https://terragrunt.gruntwork.io/docs/getting-started/install/).
- The server and the namespace: follow
  [One process with SQLite](quickstart.md#one-process-with-sqlite) in the
  quickstart. It builds the server, starts it with a test certificate, makes
  the namespace `acme`, and makes a collection and a placement rule for each
  tool. Do not skip the placement rules: without them, a new workspace
  fails with `placement.no-match`.

The examples use the server `https://localhost:8080`, the namespace `acme`, and
the certificate file `data/cert.pem` from that quickstart section. Set them
once, in a shell where `DUSTPAN_ADMIN_TOKEN` is the admin token that you gave
the server:

```sh
export SERVER=https://localhost:8080 TOKEN=$DUSTPAN_ADMIN_TOKEN CACERT=data/cert.pem
```

### 1. Make one workspace per unit

Make each workspace before the run, so no creation race occurs during the
run. The body names the workspace:

```sh
for unit in web api worker; do
  printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS --cacert "$CACERT" -X POST -H @- \
    -H 'Content-Type: application/vnd.api+json' \
    -d "{\"data\":{\"type\":\"workspaces\",\"attributes\":{\"name\":\"$unit\"}}}" \
    "$SERVER/api/v2/organizations/acme/workspaces"
done
```

The answer is `201` for each workspace. One workspace per unit directory. Two
unit directories that name one workspace merge their state into one chain.

### 2. Point each unit at its workspace

The live directory holds one directory for each unit, and one root file:

```text
live/
  root.hcl
  web/
    terragrunt.hcl
    main.tf
  api/
    terragrunt.hcl
    main.tf
  worker/
    terragrunt.hcl
    main.tf
```

The root file `root.hcl` is empty or holds your shared settings. Do not put a
`remote_state` block in it: each unit names its backend in its own `main.tf`.
Name the root file `root.hcl`. A root file named `terragrunt.hcl` runs as a
unit of its own.

Each `terragrunt.hcl` has the same content. It finds the root file:

```hcl
include "root" {
  path = find_in_parent_folders("root.hcl")
}
```

In the file `main.tf` of each unit directory, the `cloud` block names the
server and the workspace of that unit. This example is for `live/web/main.tf`.
In `api` and `worker`, change `name` to the unit name:

```hcl
terraform {
  cloud {
    hostname     = "localhost:8080"
    organization = "acme"
    workspaces {
      name = "web"
    }
  }
}
```

Give OpenTofu the token and the certificate:

```sh
printf 'credentials "localhost:8080" {\n  token = "%s"\n}\n' "$TOKEN" > dev.tfrc
export TF_CLI_CONFIG_FILE=$PWD/dev.tfrc SSL_CERT_FILE=data/cert.pem
```

### 3. Run the apply

From the `live` directory, run the apply over all units:

```sh
terragrunt run --all --non-interactive --parallelism 3 -- apply --auto-approve
```

Each unit applies in its own workspace. A held lock blocks another unit
only when both name one workspace.

### 4. Check the run

Read the state versions of each workspace. Each workspace holds one new
state version:

```sh
for unit in web api worker; do
  printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -gsS --cacert "$CACERT" -H @- \
    "$SERVER/api/v2/state-versions?filter[organization][name]=acme&filter[workspace][name]=$unit"
done
```

The units list is the cross-unit view of the run:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS --cacert "$CACERT" -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/units"
```

## Team CI

A CI job runs the same command as a laptop, against the same workspaces. The
job needs one access token. The token needs read and write on each workspace
of the run. Store the token as a secret of the CI system. Do not print it in
the job log.

### 1. Write the credentials file in the job

At the start of the job, write the OpenTofu credentials file from the secret.
No prompt is needed:

```sh
CREDS=$(mktemp)
printf 'credentials "localhost:8080" {\n  token = "%s"\n}\n' "$DUSTPAN_TOKEN" > "$CREDS"
export TF_CLI_CONFIG_FILE=$CREDS SSL_CERT_FILE=$CA_CERT_FILE
```

`CA_CERT_FILE` is a path to the server certificate that the job holds as a file.

### 2. Point each unit at its workspace

Use the layout and the `cloud` block of step 2 above. The unit directories of
the job are the same as on a laptop.

### 3. Run the apply in the job

```sh
terragrunt run --all --non-interactive --parallelism 3 -- apply --auto-approve
```

Each unit applies in its own workspace. A second CI step that locks a
workspace that is locked is refused. OpenTofu waits for the lock only when
the `-lock-timeout` option is set.
The CI log mixes the output of the units. Each line of the run names its unit
directory, so find the failing unit by that name.

Profiles and blueprints stay the first choice for a new team. Use this path
for a team that already runs Terragrunt. See
[Why profiles and blueprints stay the recommended path](../explanation/profiles-and-blueprints.md).

## Errors

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A second apply on the same workspace fails while the first apply holds the lock. | Wait for the holder to finish, then retry the unit. To release a stale lock after Ctrl-C, run the unlock command once per locked workspace. | `tofu force-unlock <lock-id>` |
| A unit with a wrong backend hostname or workspace name fails to read state. | Fix the backend hostname and workspace name, then reconfigure that unit directory. | `tofu init -reconfigure` |
| One unit fails with a refusal while the other units apply. | Grant the principal read and write on that workspace, then rerun the failed unit only. | `terragrunt apply` |
| A second CI step locks a workspace that another step already locks. | The workspace is locked by another run. Wait for the holding CI step to finish, then run the same command again. | `terragrunt run --all apply` |
| The CI job sends a missing or not valid credential. | Sign-in failed for the CI credential. Check the access token stored in the CI job, then run the same command again. | `terragrunt run --all apply` |
