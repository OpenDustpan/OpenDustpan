---
version: 1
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
- `cmd/dustpan-launcher/main.go:59-69` has the modes copy, helper and run only. It has no proxy mode.
- The e2e harness has the fake runner and the fake proxy only. Proof: e2e/job_proxy_session.go.

## What Changes

- Route and drop for the claim of a unit with proxy rules on `firecracker` and `gvisor` isolation: one route to the proxy address, and a drop of each other packet, DNS included
- Proxy mode of `dustpan-launcher`, as a user of its own, outside the step sandbox
- The client of the runner protocol routes for the proxy session (handoff token, session open), which implements the `Opener` port of `job-proxy-runtime-guard`
- Isolation probe before the first step, with the reason `network-not-isolated` and exit code 72
- Refusal of a unit with proxy rules on `process` isolation, with `runner.ErrIsolation`
- An e2e step that drives the real runner and the real launcher binary, with a make variable `E2E_FOCUS` to run one scenario
- A page in the user documentation: platform, rights, isolation kinds

Out of scope: the `kubernetes` placement (proxy Job, NetworkPolicy, P19), which a later change covers. This change adds no route and no API shape.

## Usability

- The runner operator must set rights on the host before the first claim. The error names the right, not only the failure.
- The probe waits at most 2 seconds, so a wrong rule costs 2 seconds for each claim, not a hung job.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The launcher has the modes copy, helper and run. (`cmd/dustpan-launcher/main.go:59`)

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

none

Questions considered and answered:
- Which platform? ADR 278 answers it: Linux and macOS. The route needs Linux network namespaces, so the proxy-rule path is Linux only, and the other platform fails closed.
- Which rights does the route need? ADR 330 decision 2 answers it: the coordinator sets the route and the drop. The change states the least right: `CAP_NET_ADMIN` in the network namespace of the sandbox. The proxy runs as a user of its own with no capability.
- Where does the guard of the proxy start? The change `job-proxy-runtime-guard` answers it: one proxy for each claim, started before any step.
