# Proxy rules for a job: route value and isolation probe

This guide is for the operator of the runner hosts. It says what the platform
ships today for the isolation of a job that has proxy rules, which rights the
runner host needs for the proxy, and what the reason `network-not-isolated`
in a job log means.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

No sandbox applies the route yet. The platform has the route plan, the job
proxy mode of the launcher and the isolation probe, but no isolation kind sets
the route or drops the other packets. A job with proxy rules is not isolated
by this version. Do not rely on the proxy rules to stop a direct connection of
a step.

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

## Make a pool

A pool saves the isolation kinds that it accepts. The kinds are a label of the
pool: no kind applies the route in this version.

```
curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"name":"builders","purpose":"jobs","isolation":["firecracker","gvisor"]}' \
  "$SERVER/api/dustpan/v1/namespaces/acme/runner-pools"
```

## The rights of the runner host

The job proxy runs as a user of its own, with no capability. The launcher
refuses to start the proxy as root.

## The isolation probe

Before the first step of a claim whose environment holds a proxy variable, the
launcher opens one direct connection to the IP address and the port of the
server, with a limit of 2 seconds. The server address in the command line of
the launcher must be an IP address: the launcher does not look up a name,
because a lookup that fails inside a sandbox with no route looks like a drop.

The probe reports the sandbox as isolated only for a clear sign of a drop: the
connection does not open before the limit ends, or the kernel answers that the
network is not reachable. Each other result ends the claim: the connection
opens, a host refuses it, a host is not reachable, the server address is a
name, or the probe ends for another reason. A refusal means that a host
answered, so the packet did not drop.

In each of these cases the launcher runs no step and ends the claim with the
reason `network-not-isolated` and the exit code 72. The log line says why. The
claim does not retry. Fix the route rules of the host, use an IP address for
the server, and start a new job.

## The messages of a claim that did not start

| Message | What it means | The step that helps |
| --- | --- | --- |
| `network-not-isolated`, exit code 72 | The probe did not prove a drop: the connection opened, or the result is not a clear sign of a drop. | Fix the route rules of the host, use an IP address for the server, and start a new job. |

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
