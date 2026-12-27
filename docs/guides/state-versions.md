# State versions

This guide shows how the server records the state of a stack and of a
workspace, how it marks the current version and the final version, and how to
read and to restore a version.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

The server keeps one state version for each state write of a unit. A unit is a
Pulumi stack or an OpenTofu workspace. Each state write sets the version in the
same fenced transaction as the state itself: the server writes the state and
the version together, or neither. The write needs no extra flag from the
client.

The server marks two versions of a unit:

- the **current version**: the version of the last state write. A plan and an
  apply read it.
- the **final version**: the version that ends a run. A job that waits for the
  state of a run reads it.

## The current version

Each state write sets the current version:

- A Pulumi update writes a checkpoint. The checkpoint of the update becomes the
  current version of the stack.
- An OpenTofu run writes a state version. The version that finalizes becomes
  the current version of the workspace.

An intermediate write does not end a run, so it does not set the final version.

### Read the current version of a workspace

The TFE-compatible API serves the current version of a workspace. The read
needs `unit:read` on the workspace.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- \
  https://dustpan.example.com/api/v2/workspaces/$WORKSPACE_ID/current-state-version
```

The answer is a JSON:API document. `data.id` names the current version.

```json
{
  "data": {
    "id": "sv-0123456789abcdefghij",
    "type": "state-versions",
    "attributes": {
      "status": "finalized",
      "serial": 3,
      "lineage": "6f2c1e0a-4b8d-4f2a-9c3e-1d5b7a9c0e21",
      "md5": "3f1c9d4b7a2e5068c1d8f0a4b6e2d7c9",
      "size": 4821,
      "restored-from": "",
      "client-encrypted": false
    },
    "links": {
      "self": "/api/v2/state-versions/sv-0123456789abcdefghij"
    }
  }
}
```

A workspace without state answers 404 with the code `workspace.no-state`.

`client-encrypted` is `true` when the OpenTofu CLI encrypted the state before
the upload, and `false` for a plain state. The routes that read the resources
of a state or diff two states refuse an encrypted state. Every state
version document has this attribute: the current version, one version, the
list of versions and the state at a time. A version that has no content yet,
for example in the answer to its create, has the value `null`.

### Read the state of a stack

The Pulumi Cloud-compatible API serves the state of a stack. The read needs
`unit:read` on the stack.

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -sS -H @- \
  https://dustpan.example.com/api/stacks/acme/example-project/dev/export
```

The answer holds the deployment, in the shape that `pulumi stack export`
prints:

```json
{
  "version": 3,
  "deployment": {
    "manifest": {},
    "resources": []
  }
}
```

A stack without state answers 200 with the version 3 and `"deployment": null`.

### Use several Pulumi CLI versions on one stack

When a program uses refresh before update, view resources, resource hooks,
`replaceWith`, snippets, an extension of a parameterized provider or a string
that is not valid UTF-8, or when a resource is tainted, the state gets the
version 4 with a list of these `features`, and each CLI on the stack must then
be new enough to know them: v3.254.0 or later knows all of them.

```json
{
  "version": 4,
  "features": ["replaceWith"],
  "deployment": {}
}
```

When a CLI does not know a feature in the list, `pulumi up` and
`pulumi destroy` stop, name the feature and do not change the state.
`pulumi up` prints this error:

```text
the stack 'dev' uses features that are not supported by this version of the Pulumi CLI: replaceWith.
```

`pulumi destroy` can print this text:

```text
this stack's deployment needs support for the following features: replaceWith
```

Install a newer Pulumi CLI and run the command again. A stack that uses none of
these features stays at version 3.

## The final version

The final version is the version that ends a run:

- For a stack, the end of the update sets it. The last checkpoint of the update
  is the final version.
- For a workspace, the release of the lock sets it. The last state version of
  the run is the final version.

A job that waits for the state of a run, for example a write-back job that
sends the state of a stack to Git, reads the final version. The final state
write closes that job in the same commit. So a job never reads a version from a
run that is not ended.

A write that does not end a run leaves the final version as it is.

## A duplicate final write

A final state version takes no content after it finalized. A client that sends
the same final version again gets a refusal. The server answers 403 with the
code `state-version.upload-denied`.

```json
{
  "errors": [
    {
      "status": "403",
      "title": "Forbidden",
      "detail": "Forbidden",
      "code": "state-version.upload-denied"
    }
  ]
}
```

The second write changes no version and closes no job. Push the state again
only with a new version.

## Retry after a rollback

If the server cannot write the version row, the transaction rolls back. Then
neither the state nor the version row commits, and a job that waits for the
final version keeps waiting. Push the state again: the next write starts a new
transaction.

`opendustpan doctor` does not report a state write. It checks the settings of
the install, and, with `--server`, the running server. Run it to rule out a
broken install before you push the state again.

```sh
DUSTPAN_ADMIN_TOKEN=$TOKEN opendustpan doctor --server https://dustpan.example.com
```

The server checks use the token of the client commands. Without the token, the
first check fails and the other two say that they did not run. Each line starts
with `pass`, `warn` or `fail`, and `doctor` exits 1 when a check fails. The
[doctor guide](doctor.md) lists each check and the one command that helps.
After you fix a failed check, push the state again.

## Restore an older version

A restore writes the content of an older state version as a new, current
version. It changes no infrastructure: the resources stay as they are, and the
restored state describes them again.

The restore needs `unit:write` on the unit.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST -H @- \
  https://dustpan.example.com/api/v2/state-versions/$STATE_VERSION_ID/actions/restore
```

The answer holds the new version and a message.

```json
{
  "data": {
    "id": "sv-210987654321zyxwvuts",
    "type": "state-versions",
    "attributes": {
      "status": "finalized",
      "serial": 4,
      "restored-from": "sv-0123456789abcdefghij"
    }
  },
  "meta": {
    "message": "Restore writes old state as a new version. It changes no infrastructure."
  }
}
```

A version that is not finalized answers 404 with the code
`state-version.not-found`. A lock that another principal holds answers 409 with
the code `workspace.locked`.

Each restore writes one entry of the kind `change` to the audit log, in the
transaction that makes the restored version current. The entry names the
principal, the version that the restore copied and the new version. A restore
of a Pulumi stack with
`POST /api/stacks/{namespace}/{project}/{stack}/restore/{version}` writes the
same entry. To find it, run:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- \
  "https://dustpan.example.com/api/audit/entries?organization=acme"
```

The [audit log guide](audit-log.md#restore-entries) lists each field of the
entry.

## Masked reads of state

The routes that read a resource, diff two states, or reveal one value open the
state and mask its secret values. These routes are:

- OpenTofu: `GET /api/v2/state-versions/{state_version_id}/resources`, `GET
  /api/v2/state-versions/{state_version_id}/resources/{address}`, `GET
  /api/v2/state-versions/{state_version_id}/diff` and `POST
  /api/v2/state-versions/{state_version_id}/actions/reveal`.
- Pulumi: `GET /api/stacks/{namespace}/{project}/{stack}/state/{version}/resources`,
  the route of one resource, `GET /api/stacks/{namespace}/{project}/{stack}/state/diff`
  and `POST /api/stacks/{namespace}/{project}/{stack}/state/{version}/reveal`.

The server refuses a state for a masked read in three cases. The state is too
deep when it nests more than 100 levels. The state is too large when the work
of one masked read is more than 128 MiB. A diff counts the work of both states
together. In the third case, the state is neither too deep nor too large, but
a sensitive mark of the state names a value that the server cannot find with
one rule. This happens when a mark has more than 101 tokens, or when a mark
goes below a dynamic wrapper (an object that has only the keys `value` and
`type`) and the wrapper has two readings that both fit, or the mark needs a
second wrapper. The server does not guess, because a guess can show a secret.
The answer is 413 with the error code `state-version.too-complex` for OpenTofu
and `stack.state-too-complex` for Pulumi. For the third case, the detail of
the answer says that a sensitive mark names a value that the server cannot
find with one rule. The detail does not repeat the mark. The answer holds no
value of the state.

A refused reveal writes one audit entry of the kind `reveal` with the outcome
`failure` and no value path. The server also writes one warning to its log with
the state version. A refused diff logs both state versions, because the answer
does not tell which of the two states is too deep or too large.

### Cost of a resource list

The server decodes the whole state for each of these routes. The list of
resources decodes the state version and the version before it. The size cap
of a state version (32 MiB by default) bounds the cost of one list. These
numbers come from one measurement on one machine, with both versions near the
size cap:

| Shape of the state | Size of each version | Memory that the list allocates | Time |
| --- | --- | --- | --- |
| Resources with values of about 4 KB | 31.7 MB | 0.46 GiB | 0.4 to 0.5 seconds |
| Resources with values of about 20 bytes | 27 to 29 MB | 1.1 GiB (OpenTofu), 1.5 GiB (Pulumi) | 2.9 to 3.1 seconds |

When the client closes the request, the server stops the work. The decode
checks the request each time that it reads 64 KiB of the state. The list
checks the request again after the decode and before each resource.

To get the state itself, use the routes that do not mask: the download of a
state version for OpenTofu, and the export of a stack for Pulumi. Both need
`unit:read-secrets` when they answer secret values.

## Related

- [Check an install with doctor](doctor.md) shows each check and its command.
- [Gates and access limits on state writes](state-write-gates.md) shows what the
  server checks before it lets a state write go on, and what a refusal looks
  like.
- The [TFE-compatible API](../tfe-api.md) lists the state routes of OpenTofu.
