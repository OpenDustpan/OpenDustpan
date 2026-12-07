# Run a unit with proxy rules in an isolated sandbox

This guide is for the operator of the runner hosts. It shows which isolation
kinds support the proxy rules of a unit, which rights the runner host needs,
and what the reason `network-not-isolated` in a job log means.

The proxy rules say which connections a job can make. See
[Set the proxy rules of a job](job-proxy-rules.md). The proxy settings of a
pool say where the proxy can connect. See
[Set the proxy settings of a runner pool](job-proxy-pool-settings.md). What the
job proxy does while a job runs is in
[Know what the job proxy does while a job runs](job-proxy-runtime.md).

The paths in this guide are under `/api/dustpan/v1/namespaces/{namespace}`.
Use the token of a person.

The examples use these values:

- `$TOKEN` is a personal access token. A person makes it with the steps in
  [Access tokens](access-tokens.md).
- `$SERVER` is the address of your OpenDustpan server, for example
  `https://dustpan.example.com`.

## Which isolation kinds support proxy rules

A unit with proxy rules needs a sandbox that can keep one rule: the sandbox
reaches the job proxy of its claim, and each other packet of the sandbox
drops, the DNS packets included.

| Isolation kind | Proxy rules | Note |
| --- | --- | --- |
| `firecracker` | yes | The proxy of the claim runs on the runner host. |
| `gvisor` | yes | The proxy of the claim runs on the runner host. |
| `process` | no | The start of the claim fails. See the table of messages. |
| `kubernetes` | not in this version | The proxy of the claim runs in the pod. This version sets no route for the pod. |

To make a pool for these kinds, save the isolation kinds of the pool:

```
curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"name":"builders","purpose":"jobs","isolation":["firecracker","gvisor"]}' \
  "$SERVER/api/dustpan/v1/namespaces/acme/runner-pools"
```

## The route of the sandbox

For a claim of a unit with proxy rules on `firecracker` or `gvisor` isolation,
the sandbox of the claim gets one route, to the job proxy of the claim. Each
other packet of the sandbox drops. The name of each rule host reaches the
proxy in the CONNECT request of the tool, so the sandbox needs no DNS.

The route is set before the first step and removed with the sandbox. If the
job proxy stops during a phase, the phase fails and the sandbox keeps no
direct route. See "When the proxy stops" in
[Know what the job proxy does while a job runs](job-proxy-runtime.md).

## The rights of the runner host

The step that sets the route needs the right `CAP_NET_ADMIN` in the network
namespace of the sandbox. It needs no other right on the host.

The job proxy runs as a user of its own, with no capability. The launcher
refuses to start the proxy as root.

When the runner lacks the right to set the route, the claim ends failed before
any step starts, and the message names the missing right. Give the right in
the network namespace of the sandbox only, and start a new job.

## The isolation probe

Before the first step of a claim with proxy rules, the launcher opens one
direct connection to the server, with a limit of 2 seconds. The connection is
the check of the route: when the connection opens, the sandbox has a way
around the job proxy, and the platform does not run a step.

When the connection opens, the launcher runs no step and ends the claim with
the reason `network-not-isolated` and the exit code 72. The claim does not
retry. Fix the route rules of the host, and start a new job.

## The messages of a claim that did not start

| Message | What it means | The step that helps |
| --- | --- | --- |
| `network-not-isolated`, exit code 72 | The sandbox had a direct route to the server. The route of the host dropped no packet. | Fix the route rules of the host, and start a new job. |
| `the unit <unit> has proxy rules, and the isolation process cannot keep the drop of the other packets` | The claim went to a pool whose only isolation kind is `process`. A unit with proxy rules never runs on that kind. | Make a pool with `isolation` `firecracker` or `gvisor`, and start a new job. |
| a message that names the right `CAP_NET_ADMIN` | The runner host lacked the right to set the route. | Give the right in the network namespace of the sandbox, and start a new job. |

## Check what a job got

To see the rules that the jobs of a unit get, read the rendered rules. Use the
operation of the job: `plan`, `apply`, `destroy` or `refresh`.

```
curl -H "Authorization: Bearer $TOKEN" \
  "$SERVER/api/dustpan/v1/namespaces/acme/units/<unit_id>/proxy-rules/rendered?operation=plan"
```

To see the settings of a pool, read them:

```
curl -H "Authorization: Bearer $TOKEN" \
  "$SERVER/api/dustpan/v1/namespaces/acme/runner-pools/builders/proxy-settings"
```

The answer shows `allowedRanges` and `upstreamProxy`. The upstream credential
is write-only: the answer shows `credentialSet`, never the password. To save
or change the settings, see
[Set the proxy settings of a runner pool](job-proxy-pool-settings.md).
