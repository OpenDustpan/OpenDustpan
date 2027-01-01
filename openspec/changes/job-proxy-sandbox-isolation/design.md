## Context

ADR 330 decision 2 sets the placement of the job proxy for each isolation kind. ADR 430 (owner, 2026-12-19) changes how a sandbox with proxy rules reaches the proxy: the sandbox has no network, and a Unix socket or a vsock port carries the proxy traffic. The change `job-proxy-runtime-guard` starts the proxy over the `runner.Sandbox` port and tests it with a fake sandbox. This change makes the proxy the only exit, and adds the e2e step that proves it with the real runner.

## Decisions

1. **No network, one socket (owner, 2026-12-19, tentative).** For a claim of a unit with proxy rules on `gvisor`, the sandbox runs with networking off and has loopback only. On `firecracker`, the microVM has no network card. The job proxy of the claim listens on a Unix socket of the claim on the host. `gvisor` gets that socket by a bind mount. `firecracker` reaches it through one vsock port. The tool sends the name in the CONNECT and needs no DNS.
2. **A loopback forwarder.** A new mode of `dustpan-launcher` runs in the sandbox before the first step. It listens on a loopback TCP address and copies each connection, in both directions, to the socket or the vsock port. It reads no byte of the traffic and adds no rule: the job proxy applies the rules. It refuses an address that is not loopback. The four proxy variables name its address.
3. **Probe before the first step (does not change).** The launcher opens a TCP connection to the server directly, with a limit of 2 seconds. An open connection ends the claim with `network-not-isolated` and exit code 72.
4. **No proxy on `process`.** A unit with proxy rules never runs on `process` isolation. The start fails with `runner.ErrIsolation`.
5. **No network right.** The runner needs no `CAP_NET_ADMIN` and sets no route and no drop table. The proxy has no capability and no access to the step sandbox. The coordinator on main runs the proxy in its own process, not as a user of its own as ADR 330 decision 1 says: task 6.7 closes this gap. The coordinator makes the socket of a claim in a directory of that claim that other users of the host cannot enter.
6. **Linux only.** The code uses the standard library and the `unix` constraint, with no new build tag.
7. **Probe rule: isolated only on a positive drop signal.** The probe reports `Isolated` only for two results of the dial: the dial reaches the limit of the probe while the context of the claim is still live (a dropped SYN gets no answer), or the dial fails at once with `ENETUNREACH` (the sandbox has no route to the server, which is the no-network design). Each other result fails closed and runs no step: a connection that opens, `ECONNREFUSED` (an answer came back, so a route exists), `EHOSTUNREACH`, a DNS error, an address that is not an IP literal and a port, a context of the claim that ended, and each error that the probe does not know. A fail-closed result ends the claim with `network-not-isolated` and exit code 72, and the log names the class of the result, not the address. The coordinator gives the launcher the address of the server as an IP literal, resolved on the host, because the sandbox has no DNS.
8. **A narrow export for the runner only (owner, 2026-12-19).** Only the parts that `dustpan-runner` calls move to `pkg/runner/runneronly/`: the read of the proxy variables, the probe, the refusal of `process` and the coordinator. Each package doc says that the package is for the runner of OpenDustpan only, is not for direct integration, and can change in any release without notice. The SDK surface check lists the packages, so each change shows in a diff. They are not frozen.
9. **The Firecracker kernel (owner, 2026-12-19).** An upstream longterm kernel of kernel.org, with the recommended guest configuration of Firecracker. The CI of `dustpan-runner` builds it from a pinned release and checksum. Each runner release ships the kernel that its CI built.
10. **Where the parts live.** The adapters, the kernel build and the call site of the coordinator live in `dustpan-runner` (ADR 282 decision 4). See "Where each part lives" in the proposal.
11. **The service manager starts the job proxy (ADR 489).** The runner is an ordinary user with no capability, so it cannot start a process as another user. It asks the service manager of the host. See "The job proxy service".

## Structure

The coordinator gets a socket directory, not a host address. Only the unexported constructor `listenForClaim` makes the socket of a claim. It makes a new directory with mode 0700 from the operation ID of the claim and a random part, so two claims never share a socket, and a directory that a stopped runner left never blocks the next claim of the operation. The forwarder takes a socket path or a vsock port, and a loopback address. Its constructor refuses an address that is not loopback.

## The job proxy service

ADR 489 changes ADR 330 decision 2. A slot serves one claim. Verify its configured identity and release and bind the handoff to that claim. Discard a queued connection on restart. A dynamic UID can recur, so each process must remove all writable state and close its descriptors before reuse.

**Facts.** `dustpan-runner` runs as an ordinary user, with no capability and with `NoNewPrivileges=yes`, and it refuses root. `runsc` runs without root. A runner with `CAP_SETUID` could become root, so the runner does not get that capability.

**Units.** The runner package ships two more systemd template units. An operator installs them only for units with proxy rules, and enables one slot for each claim that may run at the same time. The runner has one claim at a time today, so one slot is enough.

- `dustpan-job-proxy@.socket` is one slot. It listens on a Unix socket of the slot, with `Accept=no`, `SocketUser=` the user of the runner and `SocketMode=0600`. The job proxy never connects to it, so its user gets no right on it. Root owns the directory of the socket, and the runner checks that.
- `dustpan-job-proxy@.service` runs `dustpan-launcher proxy` for one claim. The process gets the listening socket of the slot, accepts one connection, closes the listening socket and serves that claim. The next claim gets a new process, so two claims share no process and no memory.
- The service has `DynamicUser=yes` and `User=dustpan-proxy-%i`, so each slot has a user of its own. `DynamicUser=yes` alone is not enough: systemd takes the name from the part of the unit name before the "@", so all slots would share one user. With `Accept=yes`, the name of the instance could be too long for a user name.
- The service has an empty `CapabilityBoundingSet=`, `NoNewPrivileges=yes`, and its own `MemoryMax=` and `TasksMax=`. The limits of the unit of the runner do not cover it.
- Both units have `Before=dustpan-runner.service`. systemd stops units in the opposite order, so the proxy lives until the runner ended its job.

**One claim.**

1. The coordinator makes the socket of the claim in the directory of the claim (mode 0700), as today.
2. It connects to a free slot. The proxy process sends its release. The coordinator refuses a release that is not the release of its own launcher, because the unit has a fixed path to the binary.
3. The coordinator reads the user of the process from the kernel, and checks it.
4. The coordinator sends the open listener as a file descriptor, and the handoff. It closes its own copy of the listener. The proxy user needs no right on the directory.
5. The proxy sends one ready message, and then its blocked lines for the job log. The coordinator limits their size and writes them to the job log.
6. The coordinator sends a stop message. The proxy sends its records, answers with the result, and ends. The coordinator waits for the result with a time limit, then closes the connection. If the time runs out or the connection ends before the result, the coordinator treats the proxy as lost. When the runner stops, the kernel closes the connection, so no proxy stays. The connection is close-on-exec, so no child of the runner holds it open.

**The check of the user.** `SO_PEERCRED` on the side of the runner gives the user that called `listen`, and that is the service manager (root), not the job proxy. So the runner sets `SO_PASSCRED` and reads `SCM_CREDENTIALS` of the first message. On the side of the proxy, `SO_PEERCRED` gives the user of the runner. A trial with three users on Linux confirmed both, and also the handover of the listener with no capability.

**The path.** The check of the user does not prove which program answers. The path of the slot does: only root can put a socket there.

**Start of the runner.** The runner makes one connection to each slot as a check, with a message that holds no listener and no secret. The proxy answers with its release and ends. The runner writes one line with the result, and holds at most one claim with proxy rules for each slot that passed. When the service is missing or refused, the runner claims no unit with proxy rules. It never runs the proxy as its own user instead.

| Layer | Guard | Hostile test |
| --- | --- | --- |
| socket of the service | Only the user of the runner can connect. | A third user connects. The connection fails. |
| path of the slot | The runner refuses a socket whose path a user other than root can change. | A directory of another user, a directory that others can write to, and a symbolic link. Each one is refused. |
| caller | The proxy accepts only the user that its unit names. | A caller with another user, with the mode of the socket open. The proxy ends before it reads the handoff. |
| proxy user | The coordinator refuses root, its own user, the step user and a message with no credentials. | One table of these users. Each claim fails, and the handoff is not sent. |
| file descriptors | The proxy accepts one descriptor, a listening Unix socket. | No descriptor, two descriptors, a file, a TCP listener and a connected socket. Each one is refused, and each descriptor is closed. |
| capabilities | The proxy ends when one of its five capability sets is not empty, or `no_new_privs` is not set. | Start it with one capability in each set. Each start fails. |
| files | The proxy user has no right on the files of the runner. | The proxy process opens the directory of the claim and the runner key. Each open fails. |
| messages | A limit on the size and the time, and a strict decode, on both sides. | A message that is too long, an unknown field, a second document, a silent peer. |
| loss | The end of the connection before the stop ends the sandbox. | Kill the proxy in a phase. The phase fails with `proxy-lost`. |

**A host without systemd.** The operator may run an equal service. It must guarantee three points:

1. It starts one new process for each connection, as a user that is not root, not the user of the runner and not the user of another claim that runs. The process has no capability and has `no_new_privs`.
2. Only the user of the runner can connect to its socket.
3. The process gets only the connection and its error output as open files, and nothing else of the host that is not public.

The checks of the coordinator and of the proxy are the same there. With no such service, the runner claims no unit with proxy rules.

**One user for each claim.** This is a condition of task 6.7, and CI of `dustpan-runner` tests it on a host with systemd. The test holds a connection to two slots open at the same time, and reads the user of each process from the kernel. The users differ, no user is root, and no user is the user of the runner. If the test shows one user for both, the runner accepts one slot only.

**Limits.** The placement on `kubernetes` does not change. systemd can give the user of an ended claim to a later claim. The job proxy leaves no file and no process, so the later claim finds nothing.

## Contract

- `runner.SandboxSpec` gets the field `ProxySocket string`: the path on the host of the socket of the claim. Only the coordinator sets it, and it refuses a claim whose spec already has a value. It is empty for a claim with no proxy rules. An adapter mounts this socket and no other socket of the host.
- `NewCoordinator(sb runner.Sandbox, op Opener, socketDir string, res proxy.Resolver) *Coordinator`. `Start` returns an error that wraps `ErrClaimFailed` and one of `ErrSocketDir` (a directory that is relative, missing, behind a link, not owned by the user of the runner, writable by other users, or below a parent that other users can change), `ErrOperationID` or `ErrSpecSocket`.
- `sandboxroute.ForwarderAddr` (`pkg/runner/runneronly/sandboxroute`) is `127.0.0.1:3128`, the address that the forwarder of each sandbox listens on.
- `dustpan-launcher proxy --listen-socket <path>`, `dustpan-launcher forward --listen <address> --socket <path>` and `dustpan-launcher forward --listen <address> --vsock-port <port>`. The port is a number from 1024 to 1073741823 or from 2147483648 to 4294967294: Firecracker reserves the ports between them for the connections that the host opens, and the forwarder connects only to the host (context ID 2). Each mode writes one line with `addr=` when it is ready.
- `launcher.ParseProxyFlags(rest []string) (ProxyFlags, error)` and `launcher.ParseForwardFlags(rest []string) (ForwardFlags, error)` return `ErrUsage`.

## Risks

- A sandbox that gets a network by a fault of the adapter. The probe is the second layer.
- A second host socket in the sandbox. The adapter mounts only the socket of the claim, and the e2e step in `dustpan-runner` lists the mounts.
- A forwarder that listens on a non-loopback address would let a neighbor use the proxy. Its constructor refuses it, and the sandbox has no other interface.
- The `runsc` flag for a host socket and the vsock mapping of Firecracker are not yet checked against the pinned releases. Task 5.2 confirms them.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| no network (dustpan-runner) | `runsc` with networking off; no network card in the microVM. | A step dials the server, a public address and UDP 53 directly. Each one fails. The test fails when the adapter gives the sandbox a network. |
| one socket | The coordinator makes one socket for each claim, and the adapter mounts only that one. | Two claims on one pool. A step of claim A connects to the socket path of claim B. The connection fails. |
| forwarder | Listens on loopback only, and copies bytes only to the socket of the claim. | Start the forwarder with `0.0.0.0:3128` and with a host name. Each start fails. Remove the check and the test fails. |
| proxy | The job proxy applies the rules of the claim to each request that comes over the socket. | A request to a host that the rules do not allow, sent over the socket. The proxy refuses it. |
| probe | Launcher tries a direct connection to the server before the first step. | Fake a host that allows the direct connection; the claim ends with `network-not-isolated` and exit code 72. |
| probe rule | Only a timeout at the probe limit or `ENETUNREACH` counts as isolated. | One table of dial results (refused, host unreachable, DNS error, host name, canceled context, unknown error) against `Probe`. Each one gives `Isolated: false`. Remove the rule and the test fails. |
| refusal | `process` isolation refuses a unit with proxy rules. | Start such a unit on a `process` pool; the start fails with `runner.ErrIsolation`. |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| probe time | 2 | s maximum for a direct connection attempt | each claim with proxy rules |

## Threat model

| Boundary | STRIDE | Threat | Control | Test |
| --- | --- | --- | --- | --- |
| Step sandbox to the network | T | A step opens a direct connection around the proxy. | The sandbox has no network. The probe checks it. | A step with a direct connection fails. |
| Step sandbox to the host socket | E | A step uses the socket to reach the host or another claim. | The socket leads only to the job proxy of the claim. The proxy applies the rules. | A connection to the socket of another claim fails. A request outside the rules is refused. |
| Host rights | E | The runner needs a network right on the host. | No route and no drop table, so no `CAP_NET_ADMIN`. | The e2e step in `dustpan-runner` runs the runner without `CAP_NET_ADMIN`. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Make the socket | The socket directory is missing or the proxy cannot listen. | No retry; the operator fixes the directory and starts a new job. | Claim failed before any step starts; the message names the path. |
| Start the forwarder | The socket is not in the sandbox, or the loopback address is in use. | The exit code 67 releases the claim, and another runner can take it. | No step starts; the message names the path or the address. |
| Probe | The direct connection opens. | No retry; the operator fixes the isolation of the pool. | Phase failed with `network-not-isolated`, exit code 72. |
| Probe | The dial gives a result that is not a positive drop signal. | No retry. | Phase failed with `network-not-isolated`, exit code 72; the log names the class of the result. |
| Proxy restart | The proxy of the claim stops during a phase. | No retry. | Phase failed. The sandbox still has no network. |
