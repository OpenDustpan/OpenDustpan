# Proxy rules for a job: the sandbox with no network

This guide is for the operator of the runner hosts. It says what the platform
ships today for the isolation of a job that has proxy rules, which rights the
runner host needs for the proxy, and what the reason `network-not-isolated`
in a job log means.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

**Status of this version.** No runner of this version makes the sandbox that
this guide describes. This version has the job proxy, its Unix socket, the
forwarder and the isolation probe, but no isolation kind uses them yet. A job
with proxy rules is not isolated by this version. Do not rely on the proxy
rules to stop a direct connection of a step.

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
pool: no kind makes a sandbox with no network in this version.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X POST -H @- -H "Content-Type: application/json" \
  -d '{"name":"builders","purpose":"jobs","isolation":["firecracker","gvisor"]}' \
  "$SERVER/api/dustpan/v1/namespaces/acme/runner-pools"
```

## The rights of the runner host

The runner needs no network right on the host for a job with proxy rules. It
sets no route and no packet filter, so do not give it `CAP_NET_ADMIN`.

In this version the job proxy of a sandboxed job runs in the process of the
runner, as the user of the runner. Run the runner as a user of its own that is
not root. The mode `dustpan-launcher proxy`, which runs a job proxy as a
separate process, refuses to run as root.

## The way out of the sandbox

On `firecracker` and `gvisor` isolation on Linux, the sandbox of a job with
proxy rules has only a loopback network interface. A unit with proxy rules
never runs on `process` isolation. The parts are:

1. **The proxy socket.** The job proxy of each claim listens on a Unix socket
   on the host. The coordinator makes one directory for each claim in the
   socket directory of the runner, and removes it when the job proxy stops.
   Only the user of the runner can enter it. The socket directory must exist,
   the user of the runner must own it, and no other user may write to it. Its path
   must be absolute, with at most 30 characters and no symbolic link. Other
   users must not be able to replace a parent directory. If the runner stops
   without a cleanup, an old claim directory stays: it holds a dead socket and
   no secret, and you can remove it when no runner runs.
2. **The forwarder.** `dustpan-launcher forward` runs in the sandbox before the
   first step. It listens on `127.0.0.1:3128` and carries each connection to
   the proxy socket. In a microVM, a vsock port of the host leads to that
   socket. The forwarder reads no data and applies no rule. It refuses an
   address that is not a loopback IP address.
3. **The proxy variables.** `HTTP_PROXY`, `HTTPS_PROXY`, `http_proxy` and
   `https_proxy` of the steps name the address of the forwarder and hold the
   session credential of the claim. The job proxy refuses a connection that
   does not send that credential.

If the job proxy stops during a job, the forwarder closes each new connection.
The sandbox gets no other way out.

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
claim does not retry. Fix the isolation settings of the pool, use an IP address
for the server, and start a new job.

## The messages of a claim that did not start

| Message | What it means | The step that helps |
| --- | --- | --- |
| `network-not-isolated`, exit code 72 | The probe did not prove a drop: the connection opened, or the result is not a clear sign of a drop. | Fix the isolation settings of the pool, use an IP address for the server, and start a new job. |
| `the proxy socket does not answer, so no step runs`, exit code 67 | The forwarder found no job proxy behind the path in `socket` or the port in `vsock_port`. | Check that the sandbox has the socket at that path, or that the microVM has a vsock device with that port. The claim goes back to the server, and another runner can take the job. |
| `the forwarder cannot listen, so no step runs`, exit code 67 | Another process in the sandbox uses the address in `listen`, or the sandbox has no loopback interface. | Stop that process in the image. The claim goes back to the server, and another runner can take the job. |
| `start-failed` in the job log | The job proxy did not start. The log of the runner names the cause, for example a socket directory that the runner does not own. | Fix the cause that the log names, and start a new job. |

## Check what a job got

To see the rules that the jobs of a unit get, read the rendered rules. Use the
operation of the job: `plan`, `apply`, `destroy` or `refresh`.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/units/<unit_id>/proxy-rules/rendered?operation=plan"
```

To see the settings of a pool, read them:

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/runner-pools/builders/proxy-settings"
```

The answer shows `allowedRanges` and `upstreamProxy`. The upstream credential
is write-only: the answer shows `credentialSet`, never the password. To save
or change the settings, see
[Set the proxy settings of a runner pool](job-proxy-pool-settings.md).
