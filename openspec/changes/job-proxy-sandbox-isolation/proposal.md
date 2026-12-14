---
version: 2
---

Roadmap: `docs/roadmap.md:393` (Run the job proxy as the only exit.).

## Why

**Persona: runner operator.** The runner operator hosts pools that run untrusted job code. The change `job-proxy-runtime-guard` starts one job proxy for each claim, but nothing yet stops a step from opening a direct connection around it. The operator needs the sandbox to have one route, to the proxy, so that the proxy is the only exit.

The user path this change must make work:

1. **Docs page.** The operator reads which isolation kinds support proxy rules, which rights the runner needs on the host, and that the platform is Linux, then starts the runner.
2. **E2e.** A developer runs a job on a unit with proxy rules, with the real runner and the real launcher binary. A request to an allowed host passes through the proxy. A direct connection from a step to the server fails.
3. **Console.** The developer opens the job log of a claim that ended with `network-not-isolated` and reads the reason and the exit code.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The isolation probe opens a direct connection to the server. | The launcher runs no step and reports the phase failed with the reason `network-not-isolated` and exit code 72. Fix the route rules of the host and start a new job. | `opendustpan doctor` |
| A unit with proxy rules starts on a pool that allows only `process` isolation. | The start fails with `runner.ErrIsolation` and names the unit. Add a pool with `firecracker` or `gvisor` isolation. | `opendustpan status` |
| The runner lacks the right to set the route. | The claim ends failed before any step starts. The message names the missing right. | `opendustpan doctor` |

Evidence for the claims above:

- ADR 330 decision 2 sets the route, the drop of other packets, the isolation probe and the refusal of `process`. Proof: docs/adr/0330-the-job-proxy-core-decisions.md lines 35-62 as quoted in the ADR check.
- `runner.Sandbox` is a port only: `Isolation()`, `Check(ctx)` and `Start(ctx, spec, handoffToken)`. No adapter sets a route or drops packets. Proof: pkg/runner/coordinator.go:401-445.
- `launch` selects proxy mode in `cmd/dustpan-launcher/main.go:59-64`.
- `TestJobProxySandboxRoute` uses the fake runner and the real launcher in `e2e/job_proxy_sandbox_route_test.go`.

## What Changes

- Route and drop for the claim of a unit with proxy rules on `firecracker` and `gvisor` isolation: one route to the proxy address, and a drop of each other packet, DNS included. This repository holds the route value; the adapters that apply it live in `dustpan-runner` (see "Where each part lives")
- Proxy mode of `dustpan-launcher`, as a user of its own, outside the step sandbox
- The client of the runner protocol routes for the proxy session (handoff token, session open), which implements the `Opener` port of `job-proxy-runtime-guard`
- Isolation probe before the first step, with the reason `network-not-isolated` and exit code 72. The probe reports isolated only on a positive drop signal; each other result fails closed
- Refusal of a unit with proxy rules on `process` isolation, with `runner.ErrIsolation`
- An e2e step in this repository that drives the real launcher binary with the fake runner, with a make variable `E2E_FOCUS` to run one scenario. The e2e step with the real runner, in which a direct connection from a step fails, lives in `dustpan-runner`
- A page in the user documentation: platform, rights, isolation kinds

Out of scope: the `kubernetes` placement (proxy Job, NetworkPolicy, P19), which a later change covers. This change adds no route and no API shape.

## Where each part lives (version 2)

Version 1 named no sandbox adapter, no call site of `NewCoordinator` and no drop mechanism. Version 2 names them. ADR 282 decision 4 (owner) puts the `dustpan-runner` binary and its coordinators in the repository `OpenDustpan/dustpan-runner`, so the adapters and the call site are not built in this repository.

| Part | Where | State |
| --- | --- | --- |
| Route value, `ProxyEnv`, probe, refusal of `process` (`internal/runnerroute`) | this repository | shipped in the first pull request of this change |
| Proxy mode of `dustpan-launcher`, the `Opener` client, the docs page | this repository | shipped in the first pull request of this change |
| The probe rule: isolated only on a positive drop signal (task 2.7) | this repository | #4985 implements the rule. The comment on the IP address check remains open. |
| The export of the route package and the coordinator to `pkg/` (task 5.1) | this repository | open, waits for Q2 |
| The `gvisor` adapter of `runner.Sandbox` | `dustpan-runner` | follow-up (task 5.2), waits for Q1 and Q2 |
| The `firecracker` adapter of `runner.Sandbox` | `dustpan-runner` | follow-up (task 5.2), waits for Q1, Q2 and the kernel question of ADR 137 |
| The call site of `NewCoordinator` and of `ProxyEnv` | `dustpan-runner` | follow-up (task 5.2) |
| The e2e step in which a direct connection from a step fails | `dustpan-runner` | follow-up (task 5.3) |

Evidence that this repository has no runner binary and no adapter:

- `git ls-tree --name-only origin/main cmd/` gives `clientgen`, `demo-seed`, `dustpan-launcher`, `opendustpan`, `release`, `s3bench`, `subtestcheck`, `zonegen`. No `dustpan-runner`.
- `git grep -n 'NewCoordinator(' origin/main -- '*.go'` gives only `internal/runnerproxysvc/coordinator.go` and its tests.
- `internal/runnerroute` and `internal/runnerproxysvc` are `internal/` packages. Go refuses an import of them from another module, so `dustpan-runner` cannot call `NewCoordinator` or `ProxyEnv` until they are in `pkg/` (Q2).

### The adapters

- **`gvisor`** (first). The adapter unpacks the OCI bundle of the image and runs `runsc` with an argument list (ADR 137 decision 4). For a claim of a unit with proxy rules it:
  1. makes a network namespace for the claim with one link, a veth pair. The sandbox end is the only interface in the namespace besides `lo`. The host end gets the host address that the coordinator gives to `NewCoordinator` as `hostAddr`.
  2. sets one route in the namespace: to the address of the job proxy, through the link. It sets no default route.
  3. applies the drop ruleset (below) on the host end of the link, before `runsc` starts.
  4. calls `ProxyEnv(spec)` and writes the four variables into `process.env` of the OCI spec. It never writes them into `process.args`. `ErrNoProxyEnv` means a claim with no proxy rules: the adapter keeps the environment of the image and applies no route and no drop (ADR 353).
  5. removes the ruleset, the link and the namespace in `Destroy`.
- **`firecracker`**. The same steps with a tap device as the link. The four variables go to the launcher in the guest through the vsock handoff (ADR 137 decision 5), never on the kernel command line. This adapter waits for the open question of ADR 137 (which kernel Firecracker boots and who builds it).

### The call site

The `dustpan-runner` machine coordinator builds one `runner.Sandbox` for each pool from the isolation kind of the pool. For a pool that allows `gvisor` or `firecracker`, it calls `NewCoordinator(sb, opener, hostAddr, resolver)` once, with the `Opener` client of this change and the host address of the sandbox links. The coordinator puts the proxy variables in `SandboxSpec.Env`. Each adapter calls `ProxyEnv` in its `Start`, as above. A pool that allows only `process` calls `Refuse` before `Start` for a claim with proxy rules.

### The drop mechanism (proposed, Q1)

- One nftables table for each claim, in the `netdev` family, with an `ingress` hook on the host end of the link of the sandbox. Policy `drop`. It accepts only: TCP to the address and port of the job proxy, the replies of the connections that the proxy opened toward the sandbox, and ARP or IPv6 neighbor discovery for the address of the host end. Each other frame drops, DNS (UDP and TCP port 53) included.
- The `ingress` hook of the host end sees each frame that leaves the sandbox. It sees also the frames that `runsc` writes through a packet socket, which an `output` hook inside the namespace does not see.
- The adapter applies the table with the host `nft` binary, `exec.Command("nft", "-f", "-")` and the ruleset on stdin. It uses no shell and adds no Go dependency. The ruleset text holds only values that the adapter makes (the interface name, the proxy address and port); no value from the claim or the job reaches it.

Limits of the mechanism:

- It holds only while the sandbox has one link. A second interface in the namespace goes around the drop, so the adapter refuses to start a sandbox whose namespace has a second interface after setup.
- It needs `CAP_NET_ADMIN` where the host end of the link is, which is the network namespace of the host, not only the namespace of the sandbox. Decision 4 of the design says "`CAP_NET_ADMIN` in the network namespace of the sandbox". Q1 asks the owner to accept the wider right, or to choose a per-claim outer namespace that holds the host end.
- It needs a kernel with nftables `netdev` ingress and the `nft` binary on the host. The adapter checks both in `Check(ctx)` and fails closed with a message that names the missing part.
- A ruleset that the kernel accepts but applies wrong is not found by this layer. The probe is the second layer.
- `kubernetes` and `process` do not use it.

## Usability

- The runner operator must set rights on the host before the first claim. The error names the right, not only the failure.
- The probe waits at most 2 seconds, so a wrong rule costs 2 seconds for each claim, not a hung job.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- `launch` selects proxy mode in `cmd/dustpan-launcher/main.go:62`.
- `droppedBy` in `internal/runnerroute/probe.go:116` checks the dial result. The launcher stops on an open connection or a probe error in `cmd/dustpan-launcher/probe.go:40-67`.

## ADR check

Each quote is copied from the file in `docs/adr/`.

**ADR 330: The job proxy core decisions** (owner-tagged).

- Decisions that apply: 1, 2 (current).
- Changed by: ADR 353 extends. Current rule: this ADR, with ADR 353.
- Quote: "The network namespace of the sandbox gets one route, to the address of the job proxy. The coordinator drops each other packet of the sandbox, DNS included."
- Quote: "If the connection opens, the launcher runs no step, reports the phase failed with the reason `network-not-isolated`, and ends with the exit code 72."
- Quote: "A unit with proxy rules never runs on it."
- Effect: Change builds the route, the probe and the refusal of `process` as the ADR words them.
- Conflict: none.

**ADR 282: Runners and remote runs** (owner-tagged, decision 4).

- Decisions that apply: 4 (current).
- Changed by: ADR 304 (decision 5), ADR 343 (decision 4). Current rule: this ADR, with ADR 343 decision 6.
- Quote: "The `dustpan-runner` binary, with its coordinators, `client-go` and go-containerregistry, lives in its own repository, `OpenDustpan/dustpan-runner`."
- Effect: The `gvisor` and `firecracker` adapters, the drop ruleset and the call site of `NewCoordinator` live in `dustpan-runner` (tasks 5.2 and 5.3). This repository holds the shared route value, the probe, the refusal, the proxy mode and the `Opener`.
- Conflict: none, if the adapters stay out of this repository. Version 1 put "the real runner" in this repository's e2e; version 2 moves that step to `dustpan-runner`.

**ADR 343: decision 6** (owner-tagged).

- Quote: "The runner lives in its own repository, as ADR 282 decision 4 says."
- Effect: as ADR 282.
- Conflict: none.

**ADR 137: The machine coordinator.**

- Decisions that apply: 2 (owner), 4, 5 (owner), 6.
- Changed by: ADR 139 extends decision 4; ADR 330 extends decision 6. Current rule: this ADR, with ADR 139 and 330.
- Quote (decision 2): "`gvisor` uses `runsc`" and "`process` uses its own namespaces and seccomp, and is for tests".
- Quote (decision 6): each sandbox gets its own network namespace.
- Effect: The adapters run `runsc` and Firecracker with argument lists, use the handoff of decision 5, and add the one route and the drop to the namespace of decision 6.
- Conflict: none. Open: the Firecracker kernel (Q3).

**ADR 272: The public SDK surface.**

- Decisions that apply: 4.
- Changed by: ADR 364 extends decision 4. Current rule: this ADR, with ADR 364.
- Quote: "a package that another Go module of this repository imports stays in `pkg/` and is SDK. Go lets only code inside the same module tree import `internal/`, so a wire contract between two modules must be public."
- Effect: The route package and the coordinator move to `pkg/runner/` before `dustpan-runner` calls them (task 5.1, Q2).
- Conflict: none.

**ADR 278: Supported platforms are Linux and macOS** (owner-tagged).

- Decisions that apply: 3, 4 (current).
- Changed by: -.
- Quote: "It needs no build tag. Code for the platform does not sit behind a build tag of its own."
- Effect: The route code builds for Linux with the `unix` constraint of the standard library and has no new build tag. On macOS the sandbox kinds that need it are not offered, so a unit with proxy rules fails closed with `runner.ErrIsolation`.
- Conflict: none.

**ADR 353: Gates at every step of a plan that runs untrusted code: every control is an opt-in setting** (owner-tagged).

- Decisions that apply: 1, 2.
- Quote: "The default keeps today's behavior (owner, 2026-11-07). Until a team turns a setting on, a unit behaves as it does on `main`."
- Effect: A unit with no proxy rules gets no route change.
- Conflict: none.

## Open questions

The tasks of version 1 that shipped are not blocked. Tasks 2.4, 2.5, 5.1, 5.2 and 5.3 wait for these questions. Task 2.7 waits for none.

- **Q1. The drop mechanism and its right (owner).** Proposed (PM): the `netdev` ingress table on the host end of the link, applied with the host `nft` binary, as "The drop mechanism" says. The owner decides (a) the `nft` binary or a Go netlink library (a new dependency of `dustpan-runner`), and (b) `CAP_NET_ADMIN` in the host network namespace, or a per-claim outer namespace that keeps the right inside namespaces of the claim.
- **Q2. The export to `pkg/` (owner).** `dustpan-runner` cannot import `internal/runnerroute` or `internal/runnerproxysvc`. Proposed (PM): task 5.1 moves `internal/runnerroute` to `pkg/runner/runnerroute` and the coordinator of `internal/runnerproxysvc` to `pkg/runner/proxycoord`, because ADR 272 decision 4 says: "a package that another Go module of this repository imports stays in `pkg/` and is SDK." The moved packages are then frozen like any other SDK package. The change `launcher-coordinator-step-user` has the same gap for its `runnerproxysvc` call.
- **Q3. The Firecracker kernel (owner).** ADR 137 leaves open which kernel Firecracker boots and who builds it. The `firecracker` adapter waits for it. The `gvisor` adapter does not.

Questions considered and answered:
- Which platform? ADR 278 answers it: Linux and macOS. The route needs Linux network namespaces, so the proxy-rule path is Linux only, and the other platform fails closed.
- Which rights does the route need? ADR 330 decision 2 answers it: the coordinator sets the route and the drop. The change states the least right: `CAP_NET_ADMIN` in the network namespace of the sandbox. The proxy runs as a user of its own with no capability.
- Where does the guard of the proxy start? The change `job-proxy-runtime-guard` answers it: one proxy for each claim, started before any step.
