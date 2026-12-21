# Run the operation in a disposable Job

State on main when this change was archived: the checks, the pool setting and
the audit entries exist. No coordinator creates the pod, no code starts the
handoff server, and the supervisor does not exist. No user can start a job in
this pod yet. The change `operation-lifecycle` owns these parts (task 2.1a).
The delta spec states only what main does.

Construct the pod from a private validated template. Keep the session in the helper. Give the workload a PID 1 supervisor, its own temporary home and a shared emptyDir checkout. Pin images and verify the admitted identity, mounts and security settings before handoff. Reuse runner.ServiceAccountFor. No user command runs in the helper.

## Execution and failure handling

Store intent before create. Reconcile a lost response by stable claim name,
verify the admitted template and recorded UID before adoption. Bind the
verified pod to the session before sending any permission to run. Keep the
trusted handoff and session key off the shared volume. Treat all workspace
files and workload messages as untrusted. Do not mount the coordinator
identity. Set a writable HOME and USER for numeric workload identities.
Test ordinary containers with a bounded start and completion exchange.
The spike's loopback exchange supplied no authentication and cannot serve
as the production protocol.

## Design rules

Each rule fails closed. Each refusal writes an audit entry with the outcome
denied, the claim, the pod and the reason.

1. **The pod template.** The coordinator builds the pod from the type
   `launcher.OperationPod`, which has unexported fields. Its constructor,
   `launcher.NewOperationPod`, refuses a template before the create when it
   sets `shareProcessNamespace`, `hostNetwork`, `hostPID`, `hostIPC`, a
   `hostPath` volume, a privileged container, privilege escalation, a root
   user or group, an added capability, no `RuntimeDefault` seccomp profile,
   `fsGroup`, `supplementalGroups`, an ephemeral container, an image with no
   digest, or a volume, a mount, a container or a field that the design does
   not name. The adapter puts each other field that the template sets in
   `OtherFields` (for example a lifecycle hook, a probe, `command`, `env`,
   `hostUsers`, `runtimeClassName`, `sysctls`, `procMount`, `subPath` or a
   `hostPort`), and the constructor refuses it.
   A mount path must be absolute and clean, and no mount path of a
   container can be the same as another mount path of that container or be
   under it. The design names these volumes and mounts only:

   | Volume | Source | Helper | Workload | Copy |
   | --- | --- | --- | --- | --- |
   | `checkout` | `emptyDir` on disk | write | write | - |
   | `secrets` | `emptyDir`, `medium: Memory`, size limit | - | write | - |
   | `handoff` | `emptyDir`, `medium: Memory`, size limit | write | read-only | - |
   | `private` | `emptyDir`, `medium: Memory`, size limit | write | - | - |
   | `token` | projected token of the coordinator audience | read-only | - | - |
   | `home` | `emptyDir` on disk | - | write | - |
   | `launcher` | `emptyDir` on disk | - | read-only | write |

   The pod has one init container, `copy` (the launcher image), and two
   containers, `helper` (the launcher image) and `workload` (the image of
   the unit). The helper runs the launcher binary of its own image, never a
   binary from a shared volume.
2. **The secrets volume.** Delivered credentials live only on the secrets
   volume. Three layers check that it is in memory, and each one stops the
   attack alone: the constructor (`secrets-volume`), the check of the
   admitted pod (`admitted-mismatch`), and the supervisor, which reads the
   file system type of the volume before it asks for any credential. The
   helper does not mount the secrets volume. If the supervisor finds a
   volume that is not in memory, it sends the refusal on the handoff socket
   and asks for nothing. The helper then makes no handoff and ends with exit
   code 67, and the coordinator releases the claim with the reason
   `launcher-exit`, which writes a denied audit entry. The supervisor
   deletes the credentials of a step when the step ends.
3. **The shared volume.** The helper reads each result and log file with
   `launcher.ReadShared`. It reads the entry with no symbolic link followed
   (`Lstat` through `os.Root`), refuses a symbolic link, a file that is not
   regular, a file with more than one hard link and a file above 16 MiB,
   then opens the file with `O_NOFOLLOW` and `O_NONBLOCK`, so a FIFO cannot
   block the open, and checks the open file again: the same device and
   inode, a regular file, one link and the size limit. It reads at most
   16 MiB and one byte. Defense in depth: the private volume of the helper
   is not mounted in the workload, so a link to it cannot resolve there; the
   helper check stays so that a later template change cannot skip it.
4. **The service account.** For a preview of an untrusted ref, the
   coordinator calls `runner.ServiceAccountForOperation`. It never uses the
   default service account of the pool for such a preview. It refuses a
   preview with no service account and one that `ServiceAccounts.Previews`
   does not list. Defense in depth: the coordinator checks the decision again
   before the create; it does not rely on the decision alone.
5. **The exit code.** Only the exit code of the helper goes to
   `launcher.DispositionFor`. The exit code of the workload is never a
   disposition, so user code cannot ask for a release by its exit code.
6. **The helper runs no user code.** After the workload starts, the helper
   runs no tool on the checkout (no `git`, no parser of a repository file).
   It listens on no TCP port and on no abstract socket: the handoff socket
   is its only listener. The output of a step goes to the helper through the
   supervisor, and never to the standard output of the workload container.
7. **The admitted pod.** The coordinator checks the admitted pod with
   `launcher.CheckAdmittedPod` before the handoff, and the helper asks for
   that check again before each delivery of credentials. A pod that gets an
   ephemeral container, or any change of a checked field, gets no more
   credentials.
8. **Parts that the cluster adds (ADR 427 decision 4).** ADR 434 changed the
   limits and the codes of this rule. The spec `operation-pod-check` has the
   current rule. A mutating
   admission can add a container, an init container or a volume. The check
   of the admitted pod takes the pod check of the pool:

   | Pod check | Added container or volume |
   | --- | --- |
   | `designed` (default) | ignored; each designed part must still be there, unchanged |
   | `strict` | refused with the code `volume` |

   In both modes the check refuses:
   - an added container or init container with the name of a designed
     container of another list (`admitted-mismatch`), or a second container
     with a designed name in the same list (`volume`),
   - two volumes with the name of a designed volume (`volume`),
   - an added container that mounts a designed volume (`admitted-mismatch`
     with `designed`; `volume` with `strict`, which refuses it first),
   - a designed container with one more mount (`volume`), or with a mount,
     a field or a security setting that differs from the built pod (the
     code of the failed check, else `admitted-mismatch`),
   - an ephemeral container (`volume`).

   An empty or unknown pod check counts as `strict`.

   The pod-level fields (the shared namespaces, the service account, the
   seccomp profile, the groups and the other fields) are designed parts of
   the pod. A change of one is refused in both modes. The constructor
   `NewOperationPod` is not changed: the pod that the coordinator builds has
   only designed parts.

## Contract

This section pins the contract. It follows ADR 427 and the rules above.

### Where each part lives

- `pkg/launcher` holds the pod of an operation: `OperationPod`, its
  constructor `NewOperationPod`, the template types, `CheckAdmittedPod`,
  `CheckPodEnded`, the shared-volume read `ReadShared` and the handoff
  socket. The launcher binary is the helper and the supervisor, and the
  `dustpan-runner` coordinator imports `pkg/launcher` already
  (`launcher.Args`, `launcher.DispositionFor`). `OperationPod` has
  unexported fields, so a pod exists only after its constructor checked it.
- `pkg/runner` holds `ServiceAccountForOperation`, beside
  `ServiceAccountFor`, the new fields of `Work` and `ServiceAccounts`, and
  the pool setting `Pool.PodCheck` with the values `PodCheckDesigned` and
  `PodCheckStrict`. `Pool.EffectivePodCheck` gives `designed` for an empty
  value.
- `protocol.Work` carries the effective pod check of the pool of the claim
  as `podCheck`, so that the coordinator passes it to
  `launcher.CheckAdmittedPod`. An empty or unknown value counts as `strict`
  in the coordinator: an unknown value fails closed.
- `pkg/runner/protocol` holds the release reason `operation-pod-refused`
  and its refusal codes.
- `internal/api/runnerapi` writes the audit entry of the event
  `claim-refused` for that reason, as it does for `step-user-refused`.
- The `dustpan-runner` adapter of `runner.Cluster` builds the Kubernetes
  objects from an `OperationPod`. It lives in its own repository. Dispatch
  stays off until operation-preview and operation-lifecycle pass.

### The refusal codes

Each refusal is an error that wraps `launcher.ErrPodRefused` and carries one
code. The coordinator releases the claim with the reason
`operation-pod-refused` and the code. The server checks the code with an
allowlist and writes an entry of the event `claim-refused` with the outcome
denied, the claim, the pod and the code. An unknown code is refused with
`runner.ErrInvalid` and no release occurs.

| Code | Refusal |
| --- | --- |
| `shared-namespace` | `shareProcessNamespace`, `hostNetwork`, `hostPID` or `hostIPC` |
| `host-path` | a `hostPath` volume |
| `privileged` | a privileged container, privilege escalation, a root user or group, or no `RuntimeDefault` seccomp profile |
| `capability` | an added capability, or a capability that is not dropped |
| `volume` | a volume, a mount, a container or an ephemeral container that the design does not name |
| `private-volume` | the private volume, the token, or the automatic service account token in the workload |
| `secrets-volume` | a secrets volume that is not `medium: Memory` with a size limit |
| `same-user` | the helper and the workload with the same user or group, or `fsGroup` or `supplementalGroups` |
| `image` | an image with no digest |
| `admitted-mismatch` | an admitted pod that differs from the pod that the coordinator built |
| `preview-identity` | an untrusted preview with no service account, or one without the flag |
| `workspace-reuse` | a checkout that is not a new `emptyDir` on disk, so it can hold files of an earlier operation |
| `field` | a field of the template that the design does not name |

### The handoff socket (ADR 427 decision 1)

- The helper serves `handoff.sock` in a directory that it creates in the
  handoff volume. The workload mounts the handoff volume read-only, so the
  kubelet stops the workload from creating, replacing or filling any file
  there. The helper creates the directory with the mode 0711 and checks the
  mode and the owner after the create. The socket has the mode 0666 inside
  that directory, because a connect needs write access to the socket file.
- The helper makes a key of 32 random bytes for each claim and writes it to
  `claim.key` in the same directory, with the mode 0644. No Kubernetes Secret
  holds it, so the coordinator needs no new permission. The checkout volume
  never holds it.
- For each connection the helper reads the peer user with `SO_PEERCRED`. It
  refuses a peer whose user ID is not the workload user ID. The first line
  from the peer holds the key, at most 128 bytes, read within 5 seconds. The
  helper compares it in constant time and refuses a wrong key. The helper
  serves one connection at a time. A refusal closes the connection, gives no
  credential and appends an audit entry through the job session.
- The helper starts each step, from the steps of the session. It answers a
  request for credentials only while a step of the role `tool` that it
  started runs. A process of a `hook` step that asks gets nothing, and the
  supervisor ends the processes of each step before the next step.
- Credentials of a step of the role `tool` reach the workload only through
  this socket. The supervisor writes them to the secrets volume for the
  step and deletes them when the step ends.

### The evidence of termination (ADR 427 decision 2)

`CheckPodEnded(uid, read)` takes one get of the pod by its name from the API
server, never a list by label and never a read of a cache. Any error of the
read other than NotFound gives no `PodRead`, and the pod counts as not ended.
The function returns nil only when the read is NotFound, when it names a pod
with another UID, or when it names the pod with the UID `uid` and every
container of it terminated. "Every container" holds the init containers, the
containers and the ephemeral containers. A container that has no terminated
state, and a read with no state of `copy`, `helper` or `workload`, count as
not ended. A report of the
workload is not an input of this function.

### The shared-volume read (ADR 427 decision 3)

`ReadShared(root, name)` reads `name` on the checkout volume as design rule
3 says. It refuses a name that is not local, a symbolic link, a file that is
not regular (FIFO, device, socket, directory), a file with more than one hard
link, a file above `MaxSharedRead` (16 MiB), and a file whose device and
inode change between the check and the open. A name that the root cannot
resolve inside the volume, for example through a parent directory that is a
link out of the volume, is refused with the check `missing`. Each refusal
wraps `launcher.ErrSharedRefused` and names the check.

The helper counts each refusal by its check in the step end (`HelperDenials`,
reasons `shared-<check>`). The server checks the reasons with an allowlist
and writes one audit entry with the outcome denied that names each reason and
its count. `CheckEmptyCheckout` refuses a checkout that holds a file before
the first step, with the refusal code `workspace-reuse`.

### The service account (design rule 4)

`ServiceAccountForOperation(p, w, sa)` calls `ServiceAccountFor` for a
claim that is not an untrusted preview. For an untrusted preview
(`Work.UntrustedPreview`), it refuses an empty service account and a
service account that `ServiceAccounts.Previews` does not list, with
`ErrInvalid`. It never uses `ServiceAccounts.Default` for such a claim.
"Run with no identity" needs a service account with no cloud role. The
operation-preview change names it. Until then this function refuses.

### The pod check of a pool (ADR 427 decision 4)

- `GET /api/dustpan/v1/namespaces/{ns}/runner-pools/{pool}` and the list
  show `podCheck` with its effective value, `designed` or `strict`. A pool
  that never set it shows `designed`.
- A create and an update take `podCheck`. An unknown value answers 400 with
  the field error of `podCheck`. An update writes the old and the new value
  in the audit entry of the update.
- `opendustpan runner pools list --namespace <ns> --output json` prints the
  field, because it prints the answer of the API.

### Storage and status codes

The table `runner_pools` gets the column `pod_check`, text, not null, with
the default `designed`, in the baseline of each dialect. A backup holds the
column. The release route answers 204 for a refusal that it
recorded, and 400 with the code `invalid` for an unknown refusal code.
## ADR check

See the proposal.
