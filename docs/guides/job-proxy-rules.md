# Set the proxy rules of a job

This guide shows how to save the proxy rules of a namespace and of a unit,
how to read them, and how to see the rules that a job gets.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A proxy rule says which outbound connection a job can make. A set holds the
rules of one scope. A namespace has one set, and each unit has one set. A job
gets the rules of the namespace first and the rules of the unit after them.

The paths in this guide are under `/api/dustpan/v1/`. Use the token of a
person. An empty set is valid: it has no rules and its version is 0.

## The routes

| Route | Action | Use |
| --- | --- | --- |
| `GET namespaces/{namespace}/proxy-rules` | `namespace:read` | Read the set of the namespace. |
| `PUT namespaces/{namespace}/proxy-rules` | `namespace:manage-proxy-rules` | Replace the set of the namespace. |
| `GET namespaces/{namespace}/units/{unit_id}/proxy-rules` | `unit:read` | Read the set of the unit and the joined set. |
| `PUT namespaces/{namespace}/units/{unit_id}/proxy-rules` | `unit:manage-proxy-rules` | Replace the set of the unit. |
| `GET namespaces/{namespace}/units/{unit_id}/proxy-rules/rendered` | `unit:read` | Show the joined set for one operation. For debug only. |

A save needs a fresh sign-in. The grants of a namespace administrator hold
both manage actions.

## Fields of a proxy rule

| Field | Content |
| --- | --- |
| `id` | The name of the rule, 1 to 64 bytes. |
| `operations` | A list of `plan`, `apply`, `destroy` or `refresh`. |
| `host` | The host name, at most 253 bytes. |
| `port` | The port. The default is 443. An answer shows the effective value. |
| `mode` | `inspect`, `tunnel` or `endpoint`. |
| `methods` | The HTTP methods that the rule allows. Optional. |
| `paths` | The URL paths that the rule allows, at most 64 paths of 2048 bytes. Optional. |
| `credential` | The export of a profile of the unit that the proxy adds to the request. Optional. |
| `clientCertificate` | The export of a profile of the unit that the proxy uses as client certificate. Optional. |
| `serverTrust` | The CA that the proxy trusts. The default is `system`. An answer shows the effective value. |

The server cannot yet supply profile exports to a job proxy. If a rule
names a `credential`, a `clientCertificate` or a CA other than `system`, the
server refuses the proxy handoff with HTTP 422 (`rules-not-renderable`).
It checks again when the proxy opens a session or asks for the upstream
credential. Check these fields in both the namespace and the unit. The
credential of the pool cannot supply a profile export.

Mode `inspect` ends the TLS of the client, checks the method and the path of
each request, and can add a credential. Mode `tunnel` checks the host only and
passes the bytes. Mode `endpoint` serves the host on a loopback port of the
job and checks each request.

A set has at most 256 rules and at most 64 KB.

## Save a set

Send the whole set. A save replaces the stored set.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X PUT -H @- -H "Content-Type: application/json" \
  -H 'If-Match: "<digest>"' \
  -d '{"rules":[{"id":"registry","operations":["plan","apply"],"host":"registry.example.com","mode":"tunnel"}]}' \
  "$SERVER/api/dustpan/v1/namespaces/acme/proxy-rules"
```

A read answers with `digest`, `version` and `updatedAt`, and with the digest
as `ETag`. Send that digest in `If-Match` to save only when nobody changed the
set after your read. A save with no `If-Match` always saves. Each save writes
an audit entry with the old and the new digest.

The proxy of a job joins the set of the namespace and the set of the unit. So
a save also checks the set against the stored sets of the other scope: the
set of the namespace for a unit, and the set of each unit for the namespace.
The save fails with 422 when the two sets use one `id`, or give one host and
port two modes. The message names the rule and the other scope. The refused
save writes a denied audit entry. Change the `id` or the mode in one of the
two sets.

## Read the rules of a unit

The read of a unit answers with the set of the unit and with `joined`: the
rules of the namespace, then the rules of the unit. Each item names its scope.

## See the rendered rules

`GET .../proxy-rules/rendered?operation=plan` shows the joined rules that a
job of this operation gets. Use it to debug a rule. Do not build a tool on it:
the job gets its rules from the server, not from this route.

## Errors

| Status | Code | Cause and command |
| --- | --- | --- |
| 400 | `request.if-match-invalid` | `If-Match` is not a digest in quotes. Send the `ETag` of a read. |
| 400 | `request.invalid-path` | `unit_id` is not valid. Use the ID from the unit list. |
| 400 | `request.invalid-query` | `operation` is not `plan`, `apply`, `destroy` or `refresh`. Send one of them. |
| 404 | `unit.not-found` | No unit has this ID in the namespace. List the units of the namespace. |
| 412 | `request.precondition-failed` | The set changed after your read. Read it again and send the save again. |
| 413 | `request.body-too-large` | The body is larger than 64 KB. Remove rules. |
| 415 | `request.content-type-unsupported` | The content type is not `application/json`. Set the header. |
| 422 | `request.body-invalid` | A rule is not valid, or it conflicts with a rule of the other scope. The message names the rule and the field or the scope. Correct it. |
