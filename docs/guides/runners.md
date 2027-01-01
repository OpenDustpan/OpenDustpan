# Runners

This guide shows how to pick a sweep pool of a namespace, how to read the
bounds of a sweep report, what each refusal means, and what the pod of an
operation holds. It covers the runner
protocol for sweeps: a runner polls a sweep, claims it, then sends its report
to `PUT /runner/v1/session/sweep-report`.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

The examples use a token in `$TOKEN`, the host `dustpan.example.com` and the
namespace `acme`. For the pool commands, the token needs the actions `namespace:read`,
`namespace:read-runners` and `namespace:manage-runners` on the namespace. The
[runner API reference](../reference/runner-api.md) has the fields and the
limits.

## Pick a sweep pool of the namespace

A sweep runs on a runner pool of the namespace with the purpose `sweeps`.
List the pools and pick one with that purpose:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runner-pools \
  -H @-
```

The answer lists each pool with its `name`, `id` and `purpose`. Use a pool
with `"purpose":"sweeps"`. You cannot change the purpose of an existing
pool. The server checks the pool again at claim and report time. A sweep
target names the pool by name. A runner of the pool polls and claims the
sweep, then uploads the report. The [runner pools guide](runner-pools.md)
shows how to make a pool and a join token.

## Report bounds

A sweep report is JSON Lines: one header line, then one record line for each
resource. The server checks these bounds:

| Part | Bound |
| --- | --- |
| Report | 1 GiB |
| Records | 5,000,000 |
| Line | 64 KiB |
| Tags of one record | 50 |
| Tag key | 128 bytes |
| Tag value | 256 bytes |
| Scopes of the header | 1,000 |

The server skips an empty line after the header. A record needs the provider,
the id and the type of the resource.

## Refusals

A refused report ends the sweep as failed and closes no finding. The server
writes the report encrypted and deletes it when the report is refused. Use
this command to read the pools when a refusal names the pool:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runner-pools \
  -H @-
```

| What went wrong | Status and code | What to do |
| --- | --- | --- |
| The header has a wrong format, an unknown version, or a scope or region outside the target. | `400` `invalid` | Fix the target or the runner, then start a new sweep. |
| A record has more than 50 tags, a key over 128 bytes, or a value over 256 bytes. The header has more than 1,000 scopes. | `400` `invalid` | Narrow the tags or the scopes, then start a new sweep. |
| The report is over 1 GiB, over 5,000,000 records, or a line is over 64 KiB. | `413` `invalid` | Narrow the regions and start a new sweep. |
| The pool of the claim is no longer a pool of the namespace with the sweep purpose. | `409` `claim-lost` | Put the pool back or move the target to a sweep pool, then start a new sweep. The server writes an audit entry. |
| The claim expired or another runner took it. | `409` `claim-lost` | Start a new sweep. A second upload under one claim also gets `409` `claim-lost`. |

A refused header creates no blob. A cut stream ends the sweep as failed.
The audit entry of a failed sweep names the runner and the class of the
refusal, with the outcome failure. It repeats no byte of the report.

## The pod of an operation

No user can start a job in this pod yet. No coordinator creates the pod, and
the setting `podCheck` has no effect on a job. This section describes the pod
that a later release is to start, the checks of the pod, and what each refusal
means. These parts are in this release:

- The runner pool stores the setting `podCheck`, and the API shows it.
- The launcher package has the checks of the pod and of the files. Nothing
  calls them for a job yet.
- The server records a refusal that a runner reports.

The helper, the workload and the supervisor of this section do not run yet.

In the design, a Kubernetes coordinator runs one operation in one short-lived
Job. The pod of that Job has two containers.

- The **helper** runs the launcher. It keeps the job session and the private
  files of the claim. It runs no user command.
- The **workload** runs all user code under a supervisor, which is its
  process 1. It runs as a user and a group other than the user and the group
  of the helper.
- An init container, `copy`, copies the launcher binary for the workload.

The design of the pod names these volumes:

| Volume | Kind | Helper | Workload |
| --- | --- | --- | --- |
| `checkout` | `emptyDir` on the disk of the node | read and write | read and write |
| `secrets` | `emptyDir` with `medium: Memory` and a size limit | none | read and write |
| `handoff` | `emptyDir` with `medium: Memory` and a size limit | read and write | read only |
| `private` | `emptyDir` with `medium: Memory` and a size limit | read and write | none |
| `token` | projected service account token | read only | none |
| `home` | `emptyDir` on the disk of the node | none | read and write |
| `launcher` | `emptyDir` on the disk of the node | none | read only |

The helper gives the credentials of a step to the workload only through a
Unix socket in the `handoff` volume. It answers only a peer with the user ID
of the workload and the key of the claim, and only while a step of the role
`tool` runs. It reads a result or a log file from the `checkout` volume only
when the file is a regular file with one link and at most 16 MiB.

The coordinator counts the workload as ended only when the Kubernetes API
server shows that each container of the pod terminated, or that the pod no
longer exists. A report of the workload alone is not enough.

### Parts that the cluster adds

A mutating admission webhook of the cluster can add parts to the pod after
the coordinator builds it: a container, an init container, a volume, or a
mount or an environment variable in the helper, the workload or `copy`. A
service mesh adds a sidecar. A cloud workload identity webhook adds a token
volume, mounts it read-only in each container, and adds environment
variables that name the token file. The setting `podCheck` of the runner pool
tells the coordinator what to do with these parts:

| A part that the cluster added | `designed` (the default) | `strict` |
| --- | --- | --- |
| A container or an init container with its own name that mounts no volume of the table above | Ignored | Refused: `volume` |
| A volume with its own name | Ignored | Refused: `volume` |
| A read-only mount in `copy`, `helper` or `workload` of a volume that the cluster added, outside each mount path of the pod template | Ignored | Refused: `volume` |
| An environment variable in `copy`, `helper` or `workload` with a name that the pod template does not use | Ignored | Refused: `field` for a value with `$(`, else `admitted-mismatch` |
| A mount of a volume of the table above, in any container | Refused: `volume` | Refused: `volume`, or `private-volume` when the workload mounts `private` or `token` |
| A mount in `copy`, `helper` or `workload` with write access, or of a volume that is not in the pod | Refused: `volume` | Refused: `volume` |
| A mount in `copy`, `helper` or `workload` on a mount path of the pod template, inside one, or above one (for example `/` or `/dustpan`) | Refused: `volume` | Refused: `volume` |
| An environment variable in `copy`, `helper` or `workload` with the name of an environment variable of the pod template, or with a name that is not valid | Refused: `volume` | Refused: `field` for a second variable with the same name in a container, a name that is not valid, or a value with `$(`, else `admitted-mismatch` |
| A container with the name `copy`, `helper` or `workload` | Refused: `volume` | Refused: `volume` in the same list of containers, `admitted-mismatch` in another list |
| A volume with the name of a volume of the table above | Refused: `volume` | Refused: `volume`, or the code of the volume check that fails first |

With both values, the coordinator refuses the pod when the cluster changes
or deletes a container, a volume, a mount or an environment variable of the
pod template, or a field of a container, for example the image or the
security context. The code is `admitted-mismatch`, or the code of the check
that fails first, for example `image`.

The workload can read each part that the cluster adds, for example the token
of the cloud identity of the pod. The cluster administrator decides that
reach. The credentials that OpenDustpan gives a step still go only through
the helper. To keep the cloud identity of the cluster out of the workload,
set `podCheck` to `strict`, or exclude the namespace of the Jobs from the
webhook.

A read-only mount does not block a connection to a Unix socket. With
`designed`, an added `hostPath` volume that holds a socket of the node, for
example the socket of the container runtime, gives the workload that
socket. Do not let a webhook mount a socket of the node into the pods of the
runner, or set `podCheck` to `strict`.

An added read-only mount can also cover a path of the image that is not a
mount path of the pod template, for example `/etc/ssl/certs` in the helper.
Let a webhook mount only on the paths that you expect, or set `podCheck` to
`strict`.

An added environment variable can also change how a program in the helper
or the workload runs, for example `LD_PRELOAD` or `HTTPS_PROXY`. With
`designed`, the coordinator accepts each added name that the pod template
does not use. Let a webhook add only the variables that you expect, or set
`podCheck` to `strict`.

The coordinator counts the workload as ended only when each container of
the pod terminated, also a container that the cluster added. A sidecar that
does not terminate keeps the operation from ending until the pod no longer
exists.

To see the value in effect, read the pool. The field `podCheck` is always
in the answer:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runner-pools/build \
  -H @-
```

To refuse each part that the cluster adds, set `strict`:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X PATCH https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runner-pools/build \
  -H @- \
  -d '{"podCheck":"strict"}'
```

The audit entry of the change holds the old and the new value. Another value
gets `400` with the message
`runner request is not valid: podCheck: use designed or strict.`

### Refusals of the pod

No coordinator reports these refusals yet, because no user can start a job in
this pod.

The coordinator checks the pod template before it creates the pod, and it
checks the pod again after admission, before the helper gives anything to the
workload. A refused pod starts no user code. The coordinator gives the claim
back with the reason `operation-pod-refused` and a refusal code. The server
writes an audit entry of the event `claim-refused` with the outcome denied
and the code. After 3 refusals, the phase fails.

| Refusal code | What went wrong | What to do |
| --- | --- | --- |
| `shared-namespace` | The template sets `shareProcessNamespace`, `hostNetwork`, `hostPID` or `hostIPC`. | Delete the field from the pod template of the pool. Run `opendustpan runner pools list --namespace acme` to see the pools. |
| `host-path` | The template has a `hostPath` volume. | Delete the volume from the pod template of the pool. |
| `privileged` | A container runs privileged, allows privilege escalation, can run as root, or the pod has no `RuntimeDefault` seccomp profile. | Set `runAsNonRoot`, a user and a group above 0, `allowPrivilegeEscalation: false` and the `RuntimeDefault` seccomp profile. |
| `capability` | A container adds a capability, or does not drop `ALL`. | Drop `ALL` and add nothing. |
| `same-user` | The helper and the workload have the same user or group, or the pod sets `fsGroup` or `supplementalGroups`. | Give the workload its own user and group, and delete `fsGroup` and `supplementalGroups`. |
| `image` | An image has no SHA-256 digest. | Name each image with `@sha256:` and its digest. |
| `volume` | The pod template has a volume, a mount, a container or an ephemeral container that the table above does not name. Or the cluster added a part and the pool sets `podCheck` to `strict`. Or the cluster added a part that reaches a part of the pod template (see "Parts that the cluster adds"). Or a mount path of a container is not clean, or is inside another mount path of that container. Or the pod template does not have a volume or a mount of the table above, or names no service account. | Delete the part from the pod template, or add the missing volume, mount or service account. Give each mount its own clean path. For a part that the cluster adds, exclude the namespace of the Jobs from the mutating webhook, or set `podCheck` to `designed`. Or change the webhook so that it adds only read-only mounts on other paths. |
| `private-volume` | The workload mounts `private` or `token`, or the pod mounts the service account token automatically. | Delete the mount, and set `automountServiceAccountToken: false`. |
| `secrets-volume` | The `secrets`, `handoff` or `private` volume is not in memory, or has no size limit. | Set `medium: Memory` and a size limit on the volume. |
| `workspace-reuse` | The `checkout` volume is not a new `emptyDir` on disk, or it holds a file before the first step. | Use an `emptyDir` with no medium for the checkout. |
| `field` | The template sets a field that the checks do not know, for example a lifecycle hook, a probe or `hostUsers`. Or an environment variable has a name that is not valid, is there two times, or has a value with `$(`. | Delete the field from the pod template. |
| `admitted-mismatch` | An admission controller changed the pod: the service account, an image, a user, a mount, an environment variable or a size limit. Or the pool sets `podCheck` to `strict`, and the cluster added an environment variable. Or, with `strict`, the cluster added a container with the name of a container of the pod in another list. | Exclude the namespace of the Jobs from the mutating webhook, or change the webhook so that it does not change these fields. |
| `preview-identity` | A preview of an untrusted ref names no service account, or a service account that is not allowed for untrusted previews. | Name a service account in the list of accounts for untrusted previews of the coordinator. The default service account of the pool is never used. |

The supervisor checks that the `secrets` volume is in memory before it asks
for credentials. When the volume is not in memory, the helper makes no
handoff and ends with the exit code 67. The coordinator gives the claim back with the
reason `launcher-exit` and the exit code, and the server writes an audit
entry with the outcome denied.

### Refusals of the helper

The helper counts each refused connection of the socket and each refused file
of the `checkout` volume. The end of the step carries the counts, and the
server writes one audit entry with the outcome denied that names each reason
and its count.

| Reason | What went wrong |
| --- | --- |
| `peer`, `peercred` | A process with another user ID connected to the socket, or the helper could not read its user ID. |
| `key` | The peer sent a key that is not the key of the claim. |
| `step` | The peer asked for credentials while no step of the role `tool` ran. |
| `request`, `deadline` | The peer sent a line that is too long or not valid, or sent nothing within 5 seconds. |
| `shared-symlink` | A result or a log file is a symbolic link. |
| `shared-not-regular` | A result or a log file is a FIFO, a device, a socket or a directory. |
| `shared-hard-link` | A result or a log file has more than one hard link. |
| `shared-too-large` | A result or a log file is larger than 16 MiB. |
| `shared-changed` | A result or a log file changed between the check and the read. |
| `shared-name`, `shared-missing` | The name of a file is not valid, or the file is not in the `checkout` volume. |

The [audit log guide](audit-log.md) shows how to read the entries.

## A change with no proof of completion

A runner can lose its lease after a tool changes resources. The tool might
still run. The stored state might lack those changes. If the server has
no proof that the change ended, a **change hold** blocks new changes to the
whole stack or workspace. The hold can stay after the state lock ends.
The server records a [critical notification](../reference/notification-destinations-api.md#job-notifications)
of type `job.end-not-confirmed` when the hold opens.

### Find the hold

You need `namespace:read` on the namespace. Use `unit:read` on the stack
or workspace for the inventory and `job:read` there for the job.

1. Read the [current inventory](../reference/inventory-api.md#one-unit-by-its-id)
   by ID. A new stack or workspace can take the same name.
   Each entry in `changeHolds` gives the time in UTC (`openedAt`) and the
   `reason`, for example `lease-ended`. The list contains no job IDs.
   A view at a past time omits this field.
2. If `wait` on a queued job is `change-hold`, check `waitsFor`.
   It can give the ID of the job that caused the hold.
3. Read the [job document](../reference/jobs-api.md#the-job-document)
   for the job that caused the hold.
   Check `changeHold` and look for `end-not-confirmed` in `outcomeCode`.
   The job list omits `changeHold`.

After a backup restore, check `heldUnits` in the restore API response.
It lists up to 500 IDs. If `moreHeldUnits` is true, the list is incomplete.
A hold can survive the loss of the job record.

### Check the effects before another change

Only a result that the server accepted and recorded tells you whether
the attempt succeeded or failed. If `outcome` is absent or `unknown`,
treat the result as unknown. A restore can mark the job as failed even
when the server received no result. A failed tool can leave changed
resources. A late success does not clear an open hold.

Keep the job ID, the stack or workspace ID and the time of the hold.
Ask the runner operator to check whether the tool still runs. Compare
the resources at the provider with the stored state. A drift check can
help with this comparison. It does not clear the hold.

### Final state missing

A signed result can arrive when the server has no durable final state of the
attempt. For example, the last state save failed or the server refused it.
The hold then opens with the reason code `final-state-missing` or
`final-state-refused`. A kept or lost recovery file also keeps the hold. The
job keeps its recorded result. A refresh or an unlock of the tool lock does not
clear this hold. The refusal text says "Final state missing. Further writes
are blocked."

A job can have a tool lock that is gone while the workspace still has the
hold. Check both `lock` and `changeHolds` in the
[unit document](../reference/inventory-api.md). The unit states also show
`state-not-stored`, separately from `locked`, while a hold with the reason
`final-state-missing` or `final-state-refused` stays open.

### Recovery file of a changing step

When an OpenTofu apply cannot save its state, the launcher can leave an
`errored.tfstate` file. The server accepts this file through the runner
protocol before the signed finish and through the late window after the claim
lease ends. The file is encrypted and bound to the job, attempt, invocation,
step and signed SHA-256. It never becomes a state version on its own.

Read the `unstoredState` items in the [job document](../reference/jobs-api.md#the-job-document).
Each item gives the attempt, invocation, step, result (`kept` or `lost`), the
reason of a loss, the last durable state version, the size, SHA-256 and the
expiry. A kept item also gives the stored version, person and time after a
person stores it.

A person with `job:read`, `unit:read` and `unit:read-secrets` can read the
record or download the kept file. Every download writes an audit reveal entry.

```sh
opendustpan job unstored-state show --namespace acme \
  --attempt att-0123456789abcdef0123456789abcdef \
  --invocation inv-0123456789abcdef0123456789abcdef job-1

opendustpan job unstored-state read --namespace acme \
  --attempt att-0123456789abcdef0123456789abcdef \
  --invocation inv-0123456789abcdef0123456789abcdef \
  --out errored.tfstate job-1
```

The read command creates a new file with mode 0600 and does not overwrite an
existing file. Compare the file with the stored state and the real resources
before you store it. A kept file is untrusted: a step of the job can write the
file.

A person with `unit:read-secrets`, `unit:write` and `unit:write-forced` can
store a timely kept file once, after the job ends. The store requires the original whole-workspace
hold, the expected current state version, the reviewed SHA-256, the
`state.write` gate, no manual lock, no live competing writer and no apply claim
for part of the state. It keeps the exact bytes, lineage and a higher serial,
including valid serial jumps. If the bytes already match the current state
version, the server records that version without a second write.

```sh
opendustpan job unstored-state store --namespace acme \
  --attempt att-0123456789abcdef0123456789abcdef \
  --invocation inv-0123456789abcdef0123456789abcdef \
  --sha256 SHA256 --version sv-1 job-1
```

A late file serves only as evidence and the store refuses it with 409. The
store never clears the hold. Release the hold after reconciliation with
`opendustpan units release-hold` as described below. Never overwrite a
disjoint change with a whole file.

The server keeps a kept file and its key until a person releases the hold and
the retention period ends. A hold prevents deletion even after the retention
period, and the job document shows `expiringSoon` when a reconciled file is
within 30 days of deletion. The release audit entry records the disposition of
each job's recovery file (`stored`, `kept`, `lost` or `no-file`).

When the job has no file, for example because the launcher reported a loss or
the last save failed with no file, compare the stored state with the real
resources. Reconcile the resources that the provider has, then release the
hold with a reason that records that reconciliation. There is no store action
for a file that does not exist.

### Release a change hold

If a step that can change resources has no end record, the server refuses
a second changing step in the same phase. A retry of the first start
request does not create a second record.

Leave the hold in place until the process has stopped and you have
accounted for its effects. Neither `tofu force-unlock` nor `pulumi cancel`
clears the hold. Do not edit the database or retry outside the server.

OpenTofu can report `workspace already unlocked` even when the lock
remains. With the HTTP backend, it can show only the 409 status.
Check both `lock` and `changeHolds` in the
[unit document](../reference/inventory-api.md) before another run.
A workspace can have a hold without a lock.

A person with `unit:write-forced` and the read permissions above can use
the [release API](../reference/inventory-api.md#release-a-change-hold).
Check the unit ID and every job in the preview before release.
The release allows another change. It cannot undo work at the provider.

Set `DUSTPAN_SERVER` to the server URL. Give the CLI your personal access
token through `DUSTPAN_ADMIN_TOKEN_FILE` or `DUSTPAN_ADMIN_TOKEN`. See
[client commands](../reference/configuration.md#client-commands).

For a live unit, replace the namespace, ID and reason in this command.
Keep secrets out of the reason. The server writes it to the audit log.

```sh
opendustpan units release-hold --namespace acme ws-1 --reason "The process stopped and I checked the state"
```

Type `yes` only if you can account for every job. The option `--yes`
skips the question. If you get 403 or 404, check the namespace, unit ID
and your access. If the response goes missing, read the holds again
before you try another release.

For a deleted unit, add `--deleted-at TIME`. Copy the exact UTC time
from [deleted inventory](../reference/inventory-api.md#release-a-change-hold).
The command checks that the preview names the same deletion.
Release does not restore the unit.

For an OpenTofu workspace with readable state, the server writes a new
lineage. Get fresh state before planning again. For state encrypted
by the client, the server needs the forced-write override and cannot
change the lineage. Discard old local copies and saved plans.

## Errors

A caller who cannot read the namespace gets `404`. A caller who can read the
namespace but lacks the action of the route gets `403`. A change writes one
audit entry. The [audit log guide](audit-log.md) shows how to read it.
