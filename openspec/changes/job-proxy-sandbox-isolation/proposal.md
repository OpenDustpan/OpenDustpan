---
version: 3
---

Roadmap: `docs/roadmap.md:393` (Run the job proxy as the only exit.).

## Why

**Persona: runner operator.** The runner operator hosts pools that run untrusted job code. The change `job-proxy-runtime-guard` starts one job proxy for each claim, but nothing yet stops a step from opening a direct connection around it. The operator needs a sandbox that has no network, so that the job proxy is the only exit.

The user path this change must make work:

1. **Docs page.** The operator reads which isolation kinds support proxy rules, that the runner needs no network right on the host, and that the platform is Linux, then starts the runner.
2. **E2e.** A developer runs a job on a unit with proxy rules, with the real runner and the real launcher binary. A request to an allowed host passes through the proxy. A direct connection from a step to the server fails.
3. **Console.** The developer opens the job log of a claim that ended with `network-not-isolated` and reads the reason and the exit code.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The isolation probe opens a direct connection to the server. | The launcher runs no step and reports the phase failed with the reason `network-not-isolated` and exit code 72. Fix the isolation settings of the pool and start a new job. | `opendustpan doctor` |
| A unit with proxy rules starts on a pool that allows only `process` isolation. | The start fails with `runner.ErrIsolation` and names the unit. Add a pool with `firecracker` or `gvisor` isolation. | `opendustpan status` |
| The proxy socket is missing in the sandbox, or the forwarder cannot listen on its loopback address. | The claim ends failed before any step starts. The message names the socket path or the address. | `opendustpan doctor` |

Evidence for the claims above:

- ADR 430 decision 1 (owner, 2026-12-19, tentative) replaces the route and the drop of ADR 330 decision 2 with a sandbox that has no network. ADR 430 decision 2 keeps the isolation probe. ADR 330 decision 2 keeps the refusal of `process`. Proof: the quotes in the ADR check.
- `runner.Sandbox` is a port only: `Isolation()`, `Check(ctx)` and `Start(ctx, spec, handoffToken)`. No adapter is in this repository. Proof: pkg/runner/coordinator.go:401-445.
- `launch` selects proxy mode by its name in `cmd/dustpan-launcher/main.go:76-80`. Proxy mode listens on a TCP address that `--listen` gives (`cmd/dustpan-launcher/proxymode.go:33` and `listenProxy` at :201).
- `TestJobProxySandboxRoute` uses the fake runner and the real launcher in `e2e/job_proxy_sandbox_route_test.go`.

## What Changes

Version 3 records the owner decisions of 2026-12-19 (ADR 430). The route to the proxy, the drop table and the right `CAP_NET_ADMIN` of version 2 go.

- **No network.** For the claim of a unit with proxy rules on `firecracker` and `gvisor` isolation, the sandbox has loopback only. `gvisor` runs with networking off. `firecracker` gets no network card. The adapters that do this live in `dustpan-runner` (see "Where each part lives").
- **One socket to the proxy.** The job proxy on the host listens on a Unix socket of the claim, not on a host address. On `gvisor` the coordinator mounts that socket into the sandbox. On `firecracker` one vsock port leads to it. The socket carries only the proxy traffic.
- **A loopback forwarder.** A new mode of `dustpan-launcher` runs in the sandbox before the first step. It listens on a loopback TCP address and sends each connection over the socket or the vsock port to the job proxy. The four proxy variables name that loopback address, so the tools use it as any HTTP proxy.
- **No right on the host.** The runner needs no `CAP_NET_ADMIN` for this path. `runnerroute.Capability` and the route value go.
- The proxy mode of `dustpan-launcher`, as a user of its own, outside the step sandbox (shipped). It gets a flag to listen on a Unix socket.
- The client of the runner protocol routes for the proxy session (shipped).
- The isolation probe before the first step, with the reason `network-not-isolated` and exit code 72 (shipped, does not change). With no network, a direct dial fails with "network is unreachable", which the probe counts as isolated.
- The refusal of a unit with proxy rules on `process` isolation, with `runner.ErrIsolation` (shipped, does not change).
- **A narrow export for the runner only.** The parts that `dustpan-runner` calls move to `pkg/runner/runneronly/`. Each package doc says that the package is for the runner of OpenDustpan only, is not for direct integration, and can change in any release without notice.
- **The Firecracker kernel.** The `firecracker` adapter boots an upstream longterm kernel of kernel.org with the recommended guest configuration of Firecracker. The CI of `dustpan-runner` builds it, and each runner release ships it.
- An e2e step in this repository that drives the real launcher binary with the fake runner (shipped). It gets a step for the forwarder. The e2e step with the real runner, in which a direct connection from a step fails, lives in `dustpan-runner`.
- The page in the user documentation: platform, rights, isolation kinds, the socket and the forwarder.

Out of scope: the `kubernetes` placement (proxy Job, NetworkPolicy, P19), which a later change covers. This change adds no route of the API and no API shape.

## Where each part lives (version 3)

ADR 282 decision 4 (owner) puts the `dustpan-runner` binary and its coordinators in the repository `OpenDustpan/dustpan-runner`, so the adapters and the call site are not built in this repository.

| Part | Where | State |
| --- | --- | --- |
| `ProxyEnv`, probe, refusal of `process` (`pkg/runner/runneronly/sandboxroute`) | this repository | shipped (task 5.1) |
| Proxy mode of `dustpan-launcher`, the `Opener` client, the docs page | this repository | shipped |
| The probe rule: isolated only on a positive drop signal | this repository | shipped (#4985, #5113) |
| The removal of the route value and of `Capability` | this repository | shipped (task 6.1) |
| The Unix socket listener of the proxy mode, and the coordinator that names the socket, not `hostAddr` | this repository | shipped (tasks 6.2 and 6.3) |
| The forwarder mode of `dustpan-launcher` over a Unix socket | this repository | shipped (task 6.4) |
| The vsock port of the forwarder | this repository | done (task 6.4a) |
| The export of the coordinator to `pkg/runner/runneronly/` | this repository | open (task 5.1a, after task 6.7) |
| The `gvisor` adapter of `runner.Sandbox` | `dustpan-runner` | follow-up (task 5.2) |
| The `firecracker` adapter and the kernel build in CI | `dustpan-runner` | follow-up (tasks 5.2 and 5.4) |
| The call site of the coordinator and of `ProxyEnv` | `dustpan-runner` | follow-up (task 5.2) |
| The e2e step in which a direct connection from a step fails | `dustpan-runner` | follow-up (task 5.3) |

Evidence that this repository has no runner binary and no adapter:

- `git ls-tree --name-only origin/main cmd/` gives `clientgen`, `demo-seed`, `dustpan-launcher`, `opendustpan`, `release`, `s3bench`, `subtestcheck`, `zonegen`. No `dustpan-runner`.
- `git grep -n 'NewCoordinator(' origin/main -- '*.go'` gives only `internal/runnerproxysvc/coordinator.go` and its tests.
- `internal/runnerproxysvc` is an `internal/` package. Go refuses an import of it from another module, so `dustpan-runner` cannot call `NewCoordinator` until it is in `pkg/`.

### The adapters

- **`gvisor`** (first). The adapter unpacks the OCI bundle of the image and runs `runsc` with an argument list (ADR 137 decision 4). For a claim of a unit with proxy rules it:
  1. runs `runsc` with networking off, so the sandbox has loopback only. It makes no network link, no route and no drop table.
  2. bind-mounts the Unix socket that `SandboxSpec.ProxySocket` names, and only that socket, into the sandbox at a fixed path. `runsc` must allow the sandbox to connect to a host Unix socket. Task 5.2 confirms the flags of the pinned `runsc` release for this.
  3. starts the forwarder mode of the launcher in the sandbox with the socket path and the loopback address, before the first step.
  4. calls `ProxyEnv(spec)` and writes the four variables into `process.env` of the OCI spec. It never writes them into `process.args`. `ErrNoProxyEnv` means a claim with no proxy rules: the adapter keeps the network of ADR 137 decision 6 and mounts no socket (ADR 353).
  5. removes the socket and the sandbox in `Destroy`.
- **`firecracker`**. The microVM gets no network card. The vsock device of the microVM connects a guest connection on a vsock port to a Unix socket on the host. Task 5.2 confirms this mapping against the pinned Firecracker release. The forwarder in the guest uses that vsock port in place of the socket path. The four variables go to the launcher in the guest through the vsock handoff (ADR 137 decision 5), never on the kernel command line. The microVM boots the kernel of task 5.4.

### The call site

The `dustpan-runner` machine coordinator builds one `runner.Sandbox` for each pool from the isolation kind of the pool. For a pool that allows `gvisor` or `firecracker`, it calls the exported coordinator once, with the `Opener` client of this change and a directory for the proxy sockets of the claims. The coordinator starts the proxy of each claim on its own socket. It puts the proxy variables, with the loopback address of the forwarder, in `SandboxSpec.Env`. Each adapter calls `ProxyEnv` in its `Start`, as above. A pool that allows only `process` calls `Refuse` before `Start` for a claim with proxy rules.

### Limits of the design

- The socket is the only path out of the sandbox. A second mount of a host socket would be a second path, so the adapter mounts only the socket of the claim, and the coordinator makes one socket for each claim.
- The socket gives a step a path to the job proxy, not to the host network. The proxy still applies the rules of the claim to each request.
- A sandbox that gets a network by a fault of the adapter is not found by the adapter. The probe is the second layer.
- `kubernetes` and `process` do not use this design.
- Decision 1 of ADR 430 is tentative. If a later design is better, a new ADR replaces it, and a new version of this change follows.

## Usability

- The runner operator sets no network right on the host. The docs page says this.
- The probe waits at most 2 seconds, so a sandbox with a network costs 2 seconds for each claim, not a hung job.
- An error names the socket path or the loopback address that failed, not only the failure.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- `launch` selects proxy mode by its name in `cmd/dustpan-launcher/main.go:76-80`.
- Proxy mode listens on a TCP address from `--listen` (`cmd/dustpan-launcher/proxymode.go:33`, `listenProxy` at :201).
- `NewCoordinator(sb, op, hostAddr netip.Addr, res)` in `internal/runnerproxysvc/coordinator.go:139` takes a host address. `PlanStart` uses it at :188.
- `runnerroute.New` and `runnerroute.Route` (`internal/runnerroute/route.go`) hold a route and a drop. `runnerroute.Capability` is `"CAP_NET_ADMIN"`.
- `droppedBy` in `internal/runnerroute/probe.go:135` checks the dial result. The launcher stops on an open connection or a probe error in `cmd/dustpan-launcher/probe.go:40-67`.

## ADR check

Each quote is copied from the file in `docs/adr/`. ADR 430 is on main.

**ADR 430: A proxied sandbox has no network and reaches the job proxy over a socket.**

- Decisions that apply: 1 (owner, 2026-12-19, tentative), 2 (owner), 3 (owner, 2026-12-19), 4 (owner, 2026-12-19).
- Changes: ADR 330 decision 2, ADR 137 decisions 4 and 6, ADR 272 decision 4.
- Quote (decision 1): "The coordinator mounts one Unix socket into the sandbox. The socket carries the proxy traffic to the job proxy on the host."
- Quote (decision 1): "The runner needs no `CAP_NET_ADMIN` on the host for this path. It sets no route and no drop table."
- Quote (decision 3): "The path says that they are for the runner only."
- Quote (decision 4): "CI builds it from a pinned release with its checksum. Each runner release ships the kernel that its CI built."
- Effect: Version 3 builds the no-network sandbox, the socket, the forwarder, the narrow export and the kernel build.
- Conflict: none.

**ADR 330: The job proxy core decisions** (owner-tagged).

- Decisions that apply: 1, 2.
- Changed by: ADR 353 extends. ADR 430 changes decision 2. Current rule: this ADR, with ADR 353 and ADR 430.
- Quote: "If the connection opens, the launcher runs no step, reports the phase failed with the reason `network-not-isolated`, and ends with the exit code 72."
- Quote: "A unit with proxy rules never runs on it."
- Effect: The probe and the refusal of `process` stay. The route and the drop of decision 2 go, as ADR 430 says.
- Conflict: none, with ADR 430.

**ADR 282: Runners and remote runs** (owner-tagged, decision 4).

- Decisions that apply: 4 (current).
- Changed by: ADR 304 (decision 5), ADR 343 (decision 4). Current rule: this ADR, with ADR 343 decision 6.
- Quote: "The `dustpan-runner` binary, with its coordinators, `client-go` and go-containerregistry, lives in its own repository, `OpenDustpan/dustpan-runner`."
- Effect: The `gvisor` and `firecracker` adapters, the kernel build and the call site live in `dustpan-runner` (tasks 5.2 to 5.4).
- Conflict: none.

**ADR 343: decision 6** (owner-tagged).

- Quote: "The runner lives in its own repository, as ADR 282 decision 4 says."
- Effect: as ADR 282.
- Conflict: none.

**ADR 137: The machine coordinator.**

- Decisions that apply: 2 (owner), 4, 5 (owner), 6.
- Changed by: ADR 139 extends decision 4. ADR 330 extends decision 6. ADR 430 changes decisions 4 and 6.
- Quote (decision 2): "`gvisor` uses `runsc`" and "`process` uses its own namespaces and seccomp, and is for tests".
- Effect: The adapters run `runsc` and Firecracker with argument lists and use the handoff of decision 5. A claim with proxy rules gets no network, as ADR 430 changes decision 6. Firecracker boots the kernel of ADR 430 decision 4.
- Conflict: none, with ADR 430.

**ADR 272: The public SDK surface.**

- Decisions that apply: 4.
- Changed by: ADR 364 extends decision 4. ADR 430 changes decision 4.
- Quote: "a package that another Go module of this repository imports stays in `pkg/` and is SDK."
- Effect: The parts that `dustpan-runner` calls move to `pkg/runner/runneronly/` (task 5.1). The SDK surface check lists them, but they are not frozen, as ADR 430 decision 3 says.
- Conflict: none, with ADR 430.

**ADR 278: Supported platforms are Linux and macOS** (owner-tagged).

- Decisions that apply: 3, 4 (current).
- Quote: "It needs no build tag. Code for the platform does not sit behind a build tag of its own."
- Effect: The forwarder and the socket listener use the standard library and have no new build tag. On macOS the sandbox kinds that need them are not offered, so a unit with proxy rules fails closed with `runner.ErrIsolation`.
- Conflict: none.

**ADR 353: Gates at every step of a plan that runs untrusted code: every control is an opt-in setting** (owner-tagged).

- Decisions that apply: 1, 2.
- Quote: "The default keeps today's behavior (owner, 2026-11-07). Until a team turns a setting on, a unit behaves as it does on `main`."
- Effect: A unit with no proxy rules keeps its network and gets no socket.
- Conflict: none.

## Open questions

Open questions: one, for the owner. It blocks only tasks 6.7 and 5.1a.

- **Who starts the process of the job proxy on the host?** ADR 330 decision 2 says: "the machine coordinator starts the job proxy on the host for each claim of a unit with proxy rules, as a user of its own." The runner is not root and has no capability, so it cannot start a process as another user. Proposed new sentence: "for each claim of a unit with proxy rules, the machine coordinator asks the service manager of the host to start a job proxy. The job proxy is a new process for that claim and runs as a user of its own. That user is not root and not the user of the runner. The runner gets no right to change users." See "The job proxy service" in the design.

Questions considered and answered:

- **Q1 of version 2. The drop mechanism and its right.** Answered by the owner on 2026-12-19 (ADR 430 decision 1, tentative): no drop mechanism. The sandbox has no network, and a Unix socket or a vsock port carries the proxy traffic. The owner: "I think we can start off building it that way." and "if we come up with a better idea, I'm open to hearing it." No host right is needed, so the question of `CAP_NET_ADMIN` in the host namespace goes.
- **Q2 of version 2. The export to `pkg/`.** Answered by the owner on 2026-12-19 (ADR 430 decision 3): "Sure, but keep it narrow." and "document that this is not intended to be integrated with directly". Task 5.1 moves only the called parts to `pkg/runner/runneronly/`.
- **Q3 of version 2. The Firecracker kernel.** Answered by the owner on 2026-12-19 (ADR 430 decision 4): an upstream longterm kernel with the recommended guest configuration of Firecracker, built by CI and shipped with each runner release.
- Can the steps talk to each other or to the host over the socket? No. The owner: "The Unix socket is just for carrying the proxy traffic." The socket leads to the job proxy of the claim only, and the proxy applies the rules of the claim.
- Does the probe change? No. ADR 430 decision 2 keeps it. A dial with no network fails with "network is unreachable", which the probe rule counts as isolated.
- Which platform? ADR 278 answers it: Linux and macOS. The sandbox kinds need Linux, so the proxy-rule path is Linux only, and the other platform fails closed.
- Where does the guard of the proxy start? The change `job-proxy-runtime-guard` answers it: one proxy for each claim, started before any step.
- Are the `runsc` flag for a host socket and the Firecracker vsock mapping facts? Not yet checked against the pinned releases. Task 5.2 confirms them before the adapters use them. A different flag does not change the design.
