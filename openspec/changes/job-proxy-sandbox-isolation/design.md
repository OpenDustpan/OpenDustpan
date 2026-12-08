## Context

ADR 330 decision 2 sets the placement of the job proxy for each isolation kind. The change `job-proxy-runtime-guard` starts the proxy over the `runner.Sandbox` port and tests it with a fake sandbox. This change adds the route that makes the proxy the only exit, and the e2e step that proves it with the real runner.

## Decisions

1. **One route, drop the rest.** For a claim of a unit with proxy rules on `firecracker` or `gvisor`, the coordinator sets one route in the network namespace of the sandbox, to the proxy address, and drops each other packet, DNS included. The tool sends the name in the CONNECT and needs no DNS.
2. **Probe before the first step.** The launcher opens a TCP connection to the server directly, with a limit of 2 seconds. An open connection ends the claim with `network-not-isolated` and exit code 72.
3. **No proxy on `process`.** A unit with proxy rules never runs on `process` isolation. The start fails with `runner.ErrIsolation`.
4. **Least right.** The route step needs `CAP_NET_ADMIN` in the network namespace of the sandbox. The proxy runs as a user of its own with no capability and no access to the step sandbox.
5. **Linux only.** The code uses the standard library and the `unix` constraint, with no new build tag.
6. **Probe rule: isolated only on a positive drop signal.** The probe reports `Isolated` only for two results of the dial: the dial reaches the limit of the probe while the context of the claim is still live (a dropped SYN gets no answer), or the dial fails at once with `ENETUNREACH` (the namespace has no route to the server, which is the one-route design). Each other result fails closed and runs no step: a connection that opens, `ECONNREFUSED` (an answer came back, so a route exists), `EHOSTUNREACH`, a DNS error, an address that is not an IP literal and a port, a context of the claim that ended, and each error that the probe does not know. A fail-closed result ends the claim with `network-not-isolated` and exit code 72, and the log names the class of the result, not the address. The coordinator gives the launcher the address of the server as an IP literal, resolved on the host, because the sandbox has no DNS.
7. **Where the parts live.** The adapters, the drop ruleset and the call site of `NewCoordinator` live in `dustpan-runner` (ADR 282 decision 4). See "Where each part lives" in the proposal.

## Structure

The route is a value that only the constructor makes, from the proxy address and the namespace name. A caller cannot make a route with no drop rule, because the drop is part of the same value.

## Risks

- A drop rule that the host kernel ignores. The probe is the second layer.
- A route left after a proxy restart. The route is removed with the sandbox, and a restart of the proxy fails the phase.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| route | One route to the proxy, drop of other packets. | Remove the drop and run a step that opens a direct TCP connection; the test fails when it connects. |
| probe | Launcher tries a direct connection to the server before the first step. | Fake a host that allows the direct connection; the claim ends with `network-not-isolated` and exit code 72. |
| probe rule | Only a timeout at the probe limit or `ENETUNREACH` counts as isolated. | One table of dial results (refused, host unreachable, DNS error, host name, canceled context, unknown error) against `Probe`; each one gives `Isolated: false`. Remove the rule and the test fails. |
| drop (dustpan-runner) | `netdev` ingress table, policy `drop`, on the host end of the link. | A step dials the server, a public address and UDP 53 directly; each one fails, and the test fails when the table is removed. |
| refusal | `process` isolation refuses a unit with proxy rules. | Start such a unit on a `process` pool; the start fails with `runner.ErrIsolation`. |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| probe time | 2 | s maximum for a direct connection attempt | each claim with proxy rules |

## Threat model

| Boundary | STRIDE | Threat | Control | Test |
| --- | --- | --- | --- | --- |
| Step sandbox to the network | T | A step opens a direct connection around the proxy. | limit | One route to the proxy, drop of other packets. | A step with a direct connection fails. |
| Host rights | E | The route step runs with more rights than it needs. | limit | `CAP_NET_ADMIN` in the sandbox namespace only. | A test lists the rights of the coordinator process. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Set the route | The runner lacks the right or the rule fails. | No retry; the operator fixes the right and starts a new job. | Claim failed before any step starts. |
| Probe | The direct connection opens. | No retry; the operator fixes the rules. | Phase failed with `network-not-isolated`, exit code 72. |
| Probe | The dial gives a result that is not a positive drop signal. | No retry. | Phase failed with `network-not-isolated`, exit code 72; the log names the class of the result. |
| Apply the drop table | `nft` is missing, the kernel has no `netdev` ingress, or the namespace has a second interface. | No retry. | `Check` or `Start` fails before any step; the message names the missing part. |
