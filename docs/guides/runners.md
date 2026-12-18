# Runners

This guide shows how to pick a sweep pool of a namespace, how to read the
bounds of a sweep report, and what each refusal means. It covers the runner
protocol for sweeps: a runner polls a sweep, claims it, then sends its report
to `PUT /runner/v1/session/sweep-report`.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

The examples use a token in `$TOKEN`, the host `dustpan.example.com` and the
namespace `acme`. The token needs the actions `namespace:read-runners` and
`namespace:manage-runners` on the namespace. The
[runner API reference](../reference/runner-api.md) has the fields and the
limits.

## Pick a sweep pool of the namespace

A sweep runs on a runner pool of the namespace with the purpose `sweeps`.
List the pools and pick one with that purpose:

```sh
curl -sS https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runner-pools \
  -H "Authorization: Bearer $TOKEN"
```

The answer lists each pool with its `name`, `id` and `purpose`. Use a pool
with `"purpose":"sweeps"`. An update of a pool can change its purpose, so the
claim and the report check the purpose again: a pool that lost the sweep
purpose refuses the report with 409 `claim-lost`. A sweep
target names the pool by name. A runner of the pool polls and claims the
sweep, then uploads the report. The [runner pools guide](runner-pools.md)
shows how to make a pool and a join token.

## Report bounds

A sweep report is JSON Lines: one header line, then one record line for each
resource. The server checks these bounds:

| Part | Bound |
| --- | --- |
| Report | 1 GiB |
| Records | 5,000,000 |
| Line | 64 KiB |
| Tags of one record | 50 |
| Tag key | 128 bytes |
| Tag value | 256 bytes |
| Scopes of the header | 1,000 |

The server skips an empty line after the header. A record needs the provider,
the id and the type of the resource.

## Refusals

A refused report ends the sweep as failed and closes no finding. The server
writes the report encrypted and deletes it when the report is refused. Use
this command to read the pools when a refusal names the pool:

```sh
curl -sS https://dustpan.example.com/api/dustpan/v1/namespaces/acme/runner-pools \
  -H "Authorization: Bearer $TOKEN"
```

| What went wrong | Status and code | What to do |
| --- | --- | --- |
| The header has a wrong format, an unknown version, or a scope or region outside the target. | `400` `invalid` | Fix the target or the runner, then start a new sweep. |
| A record has more than 50 tags, a key over 128 bytes, or a value over 256 bytes. The header has more than 1,000 scopes. | `400` `invalid` | Narrow the tags or the scopes, then start a new sweep. |
| The report is over 1 GiB, over 5,000,000 records, or a line is over 64 KiB. | `413` `invalid` | Narrow the regions and start a new sweep. |
| The pool of the claim is no longer a pool of the namespace with the sweep purpose. | `409` `claim-lost` | Put the pool back or move the target to a sweep pool, then start a new sweep. The server writes an audit entry. |
| The claim expired or another runner took it. | `409` `claim-lost` | Start a new sweep. A second upload under one claim also gets `409` `claim-lost`. |

A refused header creates no blob. A cut stream ends the sweep as failed.
The audit entry of a failed sweep names the runner and the class of the
refusal, with the outcome failure. It repeats no byte of the report.

## Errors

A caller who cannot read the namespace gets `404`. A caller who can read the
namespace but lacks the action of the route gets `403`. A change writes one
audit entry. The [audit log guide](audit-log.md) shows how to read it.
