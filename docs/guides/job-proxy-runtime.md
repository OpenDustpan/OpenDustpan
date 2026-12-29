# Know what the job proxy does while a job runs

This guide shows when the job proxy runs, how it reaches the server, which
settings of a runner pool change where it can connect, what the blocked line in
the job log means, and what happens when the proxy stops.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

**Status of this version.** This version builds the job proxy, but no runner
starts it yet. Until the runner wiring lands, the proxy rules do not limit the
connections of a job, and a job runs with no job proxy. You can save proxy
rules and the proxy settings of a pool now, and the API keeps them. The
sections "When the proxy runs", "How the proxy reaches the server", "Read the
blocked line", "When the proxy stops" and "A proxy that does not start" tell
what happens after that wiring. They do not describe what a job does now.

The proxy rules say which connections a job can make. See
[Set the proxy rules of a job](job-proxy-rules.md). The proxy settings of a
runner pool limit where the proxy can connect. See
[Set the proxy settings of a runner pool](job-proxy-pool-settings.md).

The paths in this guide are under `/api/dustpan/v1/namespaces/{namespace}`.
Use the token of a person.

The examples use these values:

- `$TOKEN` is a personal access token. A person makes it with the steps in
  [Access tokens](access-tokens.md).
- `$SERVER` is the address of your OpenDustpan server, for example
  `https://dustpan.example.com`.
- `<unit_id>` is the ID of the unit. `GET /api/dustpan/v1/namespaces/{namespace}/units`
  lists the unit IDs of a namespace.

## Words in this guide

- **Proxy rule set**: the proxy rules of a unit. The **joined set** is the
  proxy rules of the namespace and the proxy rules of the unit, together.
- **Claim**: one phase of a job (plan, apply, destroy or refresh) that a runner
  takes to run. Each claim has its own job proxy.
- **Session credential**: a secret that the coordinator makes for one claim.
  The job proxy of the claim accepts only connections that send it. It is not
  in the log and not in the arguments of the launcher.
- **Canonical path**: the path of a request in its one standard form. The proxy
  refuses a path that is not in this form.

## When the proxy runs

This version starts no job proxy for any job. The text of this section is the
behavior after the runner wiring lands.

The job proxy runs only for a job of a unit that has proxy rules. A unit has
proxy rules when the joined set of its namespace and of the unit has at least
one rule. For a unit with no proxy rules, no job proxy starts and the routing
of the sandbox does not change.

Each claim gets one job proxy. The proxy starts before the first step. The
steps get the address of the proxy in the variables `HTTP_PROXY`,
`HTTPS_PROXY`, `http_proxy` and `https_proxy`. A step of one claim cannot use
the proxy of another claim.

No runner of this version makes a sandbox with no network. A step that does
not use the address of the proxy can still connect to the network directly.
The proxy checks only the connections that go through it.

To see if a unit has proxy rules, read its joined set:

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/units/<unit_id>/proxy-rules"
```

An empty `joined` list means that no proxy starts for the jobs of the unit.

## How the proxy reaches the server

This is the behavior after the runner wiring lands.

The launcher and the tools of a job must reach the server host. The proxy has
one built-in tunnel for this. The tunnel allows the server host only, and no
other host. You do not write a proxy rule for the server.

The tunnel passes the TLS data without a change. The launcher keeps its own
TLS check of the server certificate. The proxy cannot read the data and cannot
accept a certificate for the launcher. A launcher that gets a wrong
certificate stops the poll.

## Set the private ranges and the upstream proxy of a pool

By default a pool allows no private range and has no upstream proxy. The proxy
of that pool refuses a rule host that resolves to a private address.

To let the proxy open a private network, save the range in CIDR form in
`allowedRanges`. To send the connections through a proxy of your network, save
its URL in `upstreamProxy`. Add `upstreamCredential` if that proxy needs a
sign-in.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X PUT -H @- -H "Content-Type: application/json" \
  -d '{"allowedRanges":["10.20.0.0/16"],"upstreamProxy":"http://proxy.example.com:3128","upstreamCredential":{"username":"runner","password":"<password>"}}' \
  "$SERVER/api/dustpan/v1/namespaces/acme/runner-pools/builders/proxy-settings"
```

Read the effective settings:

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/runner-pools/builders/proxy-settings"
```

Note these points:

- The proxy resolves the name of each rule host and checks each address. If
  one address of the host is not allowed, the proxy refuses the whole host. It
  connects only to an address that it checked.
- An upstream proxy carries the connection only. The proxy checks the resolved
  rule host first, and opens the connection to the upstream proxy only if the
  check allows it. An upstream proxy does not widen what a job can reach.
- The credential is write-only. The answer shows `credentialSet`, never the
  user name or the password.
- A pool that has no settings shows the default, with `source` set to
  `default`.
- A `PUT` replaces the stored settings, so send all of them. To clear the
  upstream proxy, send `"upstreamProxy": ""`. To clear the allowed ranges, send
  `"allowedRanges": []`. To remove only the credential, send
  `"upstreamCredential": null`. A body with no `upstreamCredential` field keeps
  the credential if the upstream proxy keeps the same endpoint. See
  [Set the proxy settings of a runner pool](job-proxy-pool-settings.md) for
  the three states of the credential.

## Read the blocked line

This is the behavior after the runner wiring lands. This version writes no
blocked line to a job log.

When the proxy refuses a request, it writes one line to the job log:

```
blocked by the job proxy: <METHOD> <host><path>: <reason>
```

The line holds the method, the host, the canonical path and one fixed reason.
It never holds a header, a body, a query value or a credential. The proxy refuses a
path that is not canonical, and the line does not show the raw path. Each part
of the line has its own allowlist. A method or a host that fails its allowlist
shows as `-`. A path that is not canonical, or that holds a byte outside
printable ASCII, is not in the line. A reason that is not a fixed reason
shows as `unknown`. So one refusal is one line.

For example:

```
blocked by the job proxy: GET registry.example.com/admin: no-rule-matched
```

The reason `no-rule-host` says that no proxy rule has this host. The reason
`no-rule-matched` says that a rule has the host, but no rule allows this
method and path. The line does not name a rule, because a job log can be
read by people who cannot read the rules. The
[records of the job proxy](job-proxy-records.md) do name it.

The reason `session-refused` says that a connection did not send the session
credential of its own claim. The reason `proxy-lost` says that the proxy
stopped during the phase. The reason `start-failed` says that the proxy or the
sandbox did not start.

A job proxy holds at most 512 open connections of the steps. When a new
connection comes at the limit, the job proxy closes the connection that has no
request for the longest time. So a step with many open connections does not stop
the calls to the server. A request that has its answer does not count, also when
its body did not come. The job proxy closes no tunnel for this limit.

Of these connections, at most 256 can be tunnels, TLS connections and plain
requests to hosts at one time, and 64 more can go to the server. The next one
gets the status 503. A connection with no byte in either direction for 150
seconds ends. These limits are fixed, and they apply to each claim: the
job proxies of one runner share its file descriptors.

One job log holds at most 1000 blocked lines. After the 1000th line, the proxy
writes this one line and no more blocked lines:

```
blocked by the job proxy: limit reached
```

The one command that helps is the read of the rules that this job got. Use the
operation of the job:

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/units/<unit_id>/proxy-rules/rendered?operation=plan"
```

If the host or the path is missing, add a rule with the steps in
[Set the proxy rules of a job](job-proxy-rules.md). If the rule exists and the
proxy still refuses the host, check the allowed ranges of the pool.

To read all the requests of a phase, also the allowed ones, see
[Read the requests of a job through the job proxy](job-proxy-records.md).

A refusal does not stop the job. The proxy answers 403, and the tool decides if
the phase goes on.

## When the proxy stops

This is the behavior after the runner wiring lands.

The proxy fails closed. It never opens a direct connection for a step.

- If the proxy cannot start, the claim ends failed before the first step. The
  job log has no step output. Do the steps in "A proxy that does not start".
  The claim does not retry.
- If the proxy stops during a phase, the requests in progress fail, and the
  launcher poll fails. The phase ends failed. The phase does not resume. Start
  a new job after the proxy works again.
- If the upstream proxy does not answer, the request fails. The proxy does not
  connect to the host directly. Fix the upstream proxy of the pool and run the
  job again.

## A proxy that does not start

This is the behavior after the runner wiring lands.

When the proxy does not start, the job log has one blocked line with a fixed
reason and no step output.

1. Read the reason in the blocked line. The reason `rules-not-renderable`
   says that the server cannot make the proxy rules of the job. The reasons
   `claim-lost`, `bad-proof` and `wrong-session-kind` say that the server
   refused the proxy session of the claim. The reason `isolation-refused` says
   that the unit has proxy rules and the runner uses the isolation `process`,
   which cannot keep them. Run the job on a pool with another isolation. The
   reason `start-failed` says that
   the proxy or the sandbox did not start. The reason `unavailable` says that
   the open of the proxy session failed for another cause.
2. Read the rules that the job got. This is the one command that helps. Use the
   operation of the job: `plan`, `apply`, `destroy` or `refresh`.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/units/<unit_id>/proxy-rules/rendered?operation=plan"
```

3. If the answer is an error, fix the proxy rules with the steps in
   [Set the proxy rules of a job](job-proxy-rules.md). For `start-failed` and
   `unavailable`, read the settings of the pool and the log of the runner.
4. Start a new job.
