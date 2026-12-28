# IP allowlists

This guide shows how to turn on IP allowlists for an installation, how to set
the list of one namespace, how to read the effective state, and how to delete
a list that locks people out.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

An IP allowlist limits the client addresses that may use an installation or a
namespace. A request from another address gets `403`.

An installation can hold two kinds of list. The installation list is the
setting `ipAllowlist.installation` of the installation, and it applies to every
request that uses a credential or starts a sign-in. A namespace list is the
setting `ipAllowlist.namespace` of one namespace. The setting
`ipAllowlist.enabled` alone turns all the lists on. The option
`--ip-allowlists` only locks it. A request must pass the installation list
first, then the namespace list. Each list is at most 64 entries and 4096
bytes.

The examples use a token in `$TOKEN` and the host `dustpan.example.com`. The
[security model](../explanation/security-model.md) explains the rules in more
detail.

## Turn on the installation list

The installation list is off by default. Read the settings resource and note
the `revision`, or the `ETag` header, for `If-Match`:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -si -H @- \
  https://dustpan.example.com/api/dustpan/v1/settings
```

The keys are `ipAllowlist.enabled` and `ipAllowlist.installation`. Turn the
list on and set it in one change:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -si -X PATCH -H @- \
  -H "Content-Type: application/merge-patch+json" \
  -H 'If-Match: "3"' \
  -H "Idempotency-Key: $(uuidgen)" \
  -d '{"ipAllowlist.enabled":true,"ipAllowlist.installation":"10.0.0.0/8,2001:db8::/32,192.0.2.7"}' \
  https://dustpan.example.com/api/dustpan/v1/settings
```

The list must hold the address of the caller. In the example, send the request
from `10.0.0.0/8`, from `2001:db8::/32` or from `192.0.2.7`, or add the address
of the caller to the list. Otherwise the answer is `400` with the code
`ip-allowlist.caller-not-listed`, and nothing changes.

The caller needs `server:manage-settings`. The answer is `200` with the new
resource and the new `ETag`. The change takes effect at once.

Only a change that reduces security needs a fresh sign-in, and only when the
installation has console sign-in (the server has a public URL). These changes
reduce security:

- `ipAllowlist.enabled` goes from `true` to `false`.
- `ipAllowlist.installation` is cleared.
- `ipAllowlist.installation` gets an entry that the old list does not cover.
  The first list of an installation that has none is such a change.

These changes need no fresh sign-in: `ipAllowlist.enabled` goes to `true`, and
the list becomes narrower or stays as wide. An access token gets `200` for them.

An access token never gives a fresh sign-in. With an access token, a change that
reduces security gets `403` with the code `mfa.fresh-step-required`, and nothing
changes. The example above sets the first list, so it gets this answer when the
installation has console sign-in. To satisfy the rule, sign in to the console
again, and make the change in the console, or with the session of that new
sign-in. The console sends the session cookie `__Host-dustpan_session` and the
`X-Dustpan-CSRF` header. When the installation has no console sign-in, no change
needs a fresh sign-in, and the access token in the example is enough. The
[settings guide](settings.md#changes-that-need-a-fresh-sign-in) explains the
rule.

The list value is one string of CIDRs or addresses, separated by commas.
The settings resource keeps and shows the string as you sent it, for example
`10.1.2.3/8,127.0.0.1,127.0.0.1`. The server reads the string as a list when it
checks a client address:

- Each item is a CIDR, such as `10.0.0.0/8`, or a single address, such as
  `192.0.2.7`. A single address counts as `/32` for IPv4, or `/128` for IPv6.
- The host bits of a CIDR are dropped. `10.1.2.3/8` counts as `10.0.0.0/8`.
- A duplicate is dropped. The order of the other items is kept.
- The list holds at most 64 distinct entries. A 65th entry gets `400`.
- An item that is not a CIDR or an address gets `400`, with the code
  `ip-allowlist.invalid-cidr`, and the message names the item. The stored list
  does not change.

An empty list denies every address while `ipAllowlist.enabled` is `true`. Set
both keys in one change, so that a client never applies a list that it did not
mean to set.

A client outside the installation list cannot sign in and cannot use an access
token. The answer is `403` with the code `access.ip-not-allowed`, and the
message names the scope that refused: `the address is outside the IP allowlist
of the installation`. The server writes an audit entry with the action
`installation:deny-ip-allowlist`, the scope and the client address. The check runs before the credential, so a refused request
reads no token and writes no sign-in entry.

The installation list applies to the Pulumi CLI and the OpenTofu CLI in the
same way as to the console: each request that carries their access token is
checked. A CLI from a refused address gets the `403` and cannot run a plan or
an apply.

## The switch and its lock

One switch turns on the installation list and the lists of the namespaces: the
setting `ipAllowlist.enabled`. There is no second switch for the namespaces.
The switch is off by default.

A request reads the switch one time, when the server admits it. A change of
the switch applies to the next request at once. A request that is already
running keeps the value that it read for up to 30 seconds.

The option `--ip-allowlists`, or `DUSTPAN_IP_ALLOWLISTS`, locks the switch.
`--ip-allowlists=true` locks it on. `--ip-allowlists=false` locks it off. While
the lock is set, the setting does not change until the next start. A lock to off
writes a warning to the log and an audit entry at each start. The server needs a
settings store to run the feature. Without a store, a lock to on does not start.

Read `GET /api/dustpan/v1/namespaces/{namespace}/settings` to check the lock.
When the operator locks the switch, the answer includes `ipAllowlist.enabled`
with `scope: installation`, `source: static` and `locked: true`. The value
shows whether the operator locked the switch on or off. Only the operator can
change it. The namespace answer does not include the installation list.
When a restart adds, changes or clears the lock, each namespace gets a
new settings revision. If a `PATCH` returns 412, read the settings again
and use the current `ETag` for `If-Match`.

When the lock is off, each namespace gets an audit entry with the action
`ip-allowlist.lock-applied` and the state `off`. A new namespace gets the entry
when you create it. A restart with the same lock adds no namespace entry.
After a lock to off, a lock to on adds an entry with the state `on`.
A first lock to on or a start without a lock adds no namespace entry.

The server refuses two changes that would lock every credential out:

- A start with `--ip-allowlists=true` refuses to run when the installation
  list `ipAllowlist.installation` is empty or does not decode. The error names
  `--ip-allowlists` and `ipAllowlist.enabled`, and gives the steps to store a list. To fix it, start with `--ip-allowlists=false`,
  set the list, and then add `--ip-allowlists=true`. The refusal writes a
  warning to the log and an audit entry with the outcome `denied`.
- A `PATCH /api/dustpan/v1/settings` that leaves `ipAllowlist.enabled` on with
  an installation list that is empty, does not decode, or does not contain the
  address of the caller gets `400`. The code is `ip-allowlist.empty-list` for a
  list that is empty or does not decode, and `ip-allowlist.caller-not-listed`
  when the list does not hold the address of the caller. The change writes
  nothing. The refusal writes an audit entry with the outcome
  `denied`. To fix it, put the address of the caller in the same patch, or
  turn the switch off.

To recover from a list that locks every credential out, or to stop the feature,
restart the server with `--ip-allowlists=false`. The lists stay stored and do
not apply. Set the list again, and then start without the option, or with
`--ip-allowlists=true`.

| Setting | Effect |
| --- | --- |
| `--ip-allowlists` | Locks the switch `ipAllowlist.enabled`: `true` is on and `false` is off. The default is no lock. |

Behind a reverse proxy, also set the trusted proxies. Otherwise every client
appears to come from the proxy's address. Use `--trusted-proxies` and
`--trusted-proxy-header` for this.

## Set the list of a namespace

The list of a namespace is the setting `ipAllowlist.namespace` of the
settings of the namespace. `PATCH /api/dustpan/v1/namespaces/{namespace}/settings`
sets it. The caller needs `namespace:manage-settings` and
`namespace:manage-ip-allowlist` on the namespace. Send the revision that you
read in `If-Match`, an `Idempotency-Key`, and the content type
`application/merge-patch+json`:

```json
{"ipAllowlist.namespace": "10.0.0.0/8,2001:db8::/32,192.0.2.7"}
```

The view `/api/dustpan/v1/namespaces/{namespace}/settings/ip-allowlist`
does the same with `GET` and `PATCH`. It shows only the settings
`ipAllowlist.*`, and it has the same revision, `ETag`, audit entry and rules as
the settings of the namespace.

The value is a list of addresses or networks, joined with a comma:

- Each item is a CIDR, such as `10.0.0.0/8`, or a single address, such as
  `192.0.2.7`.
- The list holds at most 64 entries.
- The value is at most 4096 bytes.
- An empty value gets `400`. To delete the list, send `null`.

An item that is not a CIDR or an address, a 65th entry, an empty value or a
value over 4096 bytes gets `400` with the code `ip-allowlist.invalid-cidr`.
The message names the item or the limit.

The first list of a namespace and a narrower list need no fresh sign-in. A
change that lets in an address that the old list did not let in needs a fresh
sign-in when the setting `freshAuthEnabled` is on. A stored access token then
gets `403` with `mfa.fresh-step-required`. Make the change in the console.

Each change writes an audit entry `namespace:manage-settings` in the audit
log of the namespace, with the old and the new value. A refusal of a caller
without `namespace:manage-ip-allowlist` writes an audit entry with the outcome
`denied`.

## Read the list

`GET /api/dustpan/v1/namespaces/{namespace}/settings` shows the setting
`ipAllowlist.namespace` with its value and its source. The caller needs
`namespace:read-settings` and `namespace:manage-ip-allowlist`. For a caller
without `namespace:manage-ip-allowlist`, the answer does not show the setting.

- The source `database` and a value: the namespace holds the list.
- The source `default` and the value `""`: the namespace has no list.

The list applies when the setting `ipAllowlist.enabled` of the installation
is on and the namespace holds a list. A namespace with no list allows every
address that the installation list allows. An unknown namespace answers `404`
with the code `namespace.not-found`.

When the feature is off, the list stays stored and does not apply.

## Delete the list

Send `null` for the key:

```json
{"ipAllowlist.namespace": null}
```

The delete lets in each address, so it needs a fresh sign-in when the setting
`freshAuthEnabled` is on. The caller needs `namespace:manage-settings` and
`namespace:manage-ip-allowlist`. The delete works when the feature is off. A
delete of a namespace that has no list changes nothing and writes no audit
entry.

## What the list applies to

When the feature is on, a namespace settings request from outside the list
gets `403` with the code `access.ip-not-allowed` and the
message `forbidden`. The answer does not name the list or the namespace.

The namespace check runs when a route checks access to a namespace, a
stack or a workspace. The OpenTofu upload and Pulumi update lease routes
check the address after they check the capability token.

The check of a route with a namespace in its path runs before the server looks
up the object. Some routes take the namespace from the
query: the routes that restore or purge a deleted unit, and the routes with the
query value `unit`, for example the lock of one unit. They give the same protection. A caller from a refused address gets the same answer for an
object that exists and for one that does not, also when the caller has a role
on one collection only. The audit entry of the refusal has the action
`namespace:read` and names the route in its reason.

The TFE-compatible route that creates an agent token has only the ID of a runner
pool in its path. From a refused address it returns the `404` of an unknown pool.

The response format depends on the route. For example, the OpenTofu HTTP
state endpoint returns `403` with the text `permission denied`.

### Notifications stop

When the feature is on and a namespace has a list, the server sends no
notification of that namespace. The server checks the access of the creator of
each subscription before it sends. That check has no client address, so the list
refuses it.

If you need the notifications of a namespace, do not set a list on it. The
audit log has a denied entry that says that an IP allowlist refuses the server.

After you delete the list or turn the feature off, read `state` of each
subscription of the namespace:

- `active`: do nothing. The subscription starts again by itself with the next
  notification. The server does not send the notifications that arrived while
  the list was on.
- `suspended`, with a `reason` that names the IP allowlist: resume it. This
  occurs when a delivery was pending while the list was on.

To resume a subscription, read it and send it back with `state` set to `active`.
Send the same `version`, `sink` and `filter`. Without `filter`, the subscription
selects each notification.

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X PUT -H @- \
  -d '{"version":3,"sink":"snk-...","state":"active","filter":{"types":["job.*"]}}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/subscriptions/sub-...
```

The change makes you the creator of the subscription, so the server checks your
access from then on. See
[Notification destinations](../reference/notification-destinations-api.md).

## Which credentials the lists apply to

When the setting `ipAllowlist.enabled` is on, the lists apply to every
credential of a principal:

- a console session, an access token and a token from the token exchange,
- a SCIM token, a job token and a runner token,
- the bootstrap administrator token.

No option exempts a credential. Before you turn the lists on, or before you
set the list of a namespace, add the networks of your runners, your SCIM
clients and your workloads to the lists. Otherwise their requests get `403`
with the code `access.ip-not-allowed`.

A request must pass each list that is on and that applies to it: the
installation list, the list of the namespace of the object and the list of the
access token. Any list that refuses the address refuses the request. The
download from the signed URL of a plugin has no access token: see
[Set the list of an access token](#set-the-list-of-an-access-token).

The installation list applies to the break-glass accounts too. If no address of
a break-glass person is in the installation list, the way out is host recovery
on the host of the server: see [host recovery](host-recovery.md). The check of
the working break-glass accounts does not count network reach: a change of a
list never answers `principal.no-working-break-glass`.

## What a list shows

When the feature is on, a list leaves out each namespace whose list does not
contain the client address. A list never shows a namespace, or a stack, a
workspace or a collection in it, that a request from the same address cannot
open.

This applies to every principal that is not exempt, also to a principal whose
grant covers every object: an administrator, or a principal with a grant on
the installation. For that principal:

- `GET /api/server/namespaces` leaves out the namespace, and its `total` does
  not count it.
- `GET /api/dustpan/v1/me/access/objects` answers `"all": true` and names the
  namespace in `excluded.namespaces`. `all` covers every object except the
  objects of the namespaces in that list.
- The list of the deleted stacks and workspaces of the namespace holds none.

The namespace lists apply to the bootstrap administrator token too.
Use an address in both the installation list and the namespace list.

To find the namespaces that a list leaves out for your address, read your
access:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "https://dustpan.example.com/api/dustpan/v1/me/access/objects?type=namespace"
```

```json
{"type": "namespace", "action": "namespace:read", "all": true,
 "excluded": {"namespaces": ["acme"]}, "objects": [], "total": 0, "nextPageToken": ""}
```

Three health probe paths are outside the installation list: `/health/live`,
`/health/ready` and `/health/ready/<component>`. They answer from the state of
the process, they do not authenticate a credential and they do not read a
token. The path must match exactly, in lower case, in its decoded and its
escaped form. Any other path, including `/api/server/metrics`, is checked.

## Set the list of an access token

An access token can have its own list. A request with the token from an
address outside the list gets `403` with the code `access.ip-not-allowed`
and the scope `token`. The answer does not name the token. The token list
applies when the setting `ipAllowlist.enabled` is on, in addition to the
installation list and the namespace lists: a request must pass each list.

Who sets the list:

- The maker of a personal token, with
  `PUT /api/dustpan/v1/me/tokens/{id}/ip-allowlist`.
- A holder of `principal:manage-tokens` on the service principal of a service
  token, with `PUT /api/server/service-tokens/{id}/ip-allowlist`. This route
  answers the same `403` for a token that does not exist, a personal token and
  a caller without the action.

No other person sets the list of a personal token. A change asks for no fresh
sign-in, as a revoke does.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X PUT -H @- \
  -d '{"cidrs":["203.0.113.0/24"]}' \
  "https://dustpan.example.com/api/dustpan/v1/me/tokens/tok-0123/ip-allowlist"
```

The answer is `200` with the token. Its field `ipAllowlist` holds the list,
and `[]` when the token has none. `GET /api/dustpan/v1/me/tokens` shows the
field for each token. The body follows the rules of a namespace list: at most
64 entries, at most 4096 bytes, and no empty list. A bad list gets `400` with
the code `ip-allowlist.invalid-cidr`.

`DELETE` on the same path deletes the list and answers `204`.

A request made with the token itself can only narrow the list of that token.
A list that lets in an address that the stored list does not let in, and a
delete of the list, get `403` with the code `ip-allowlist.widen-refused`, and
the list stays. A request made with another token, or from a console session,
can widen the list.

A rotation keeps the list: the new token gets the list of the old token.

The list of an access token does not apply to the download from the signed URL
of a Pulumi plugin. The server checks the IP allowlist of an access token when
the token asks for the URL, not at the download. A URL from a token that is
limited to one network also works from another network until the URL expires, at
most 360 seconds after the server made it. The installation list and the
namespace list still apply to the download.

Each change writes an audit entry `token:set-ip-allowlist` or
`token:remove-ip-allowlist` with the caller and the token. A refused change
writes the same action with the outcome `failure`.

### Recovery when a token list excludes a runner

A CI pipeline whose runner is outside the list of its token gets `403` with
`access.ip-not-allowed`. The token itself cannot widen its list. To recover:

1. Sign in to the console as the maker of the token, or as a holder of
   `principal:manage-tokens` for a service token.
2. Delete the list of the token, or set a list that holds the address of the
   runner.
3. Or revoke the token and make a new one.

## Audit

Each change to a list writes one entry. The action is `namespace:set-ip-allowlist`
for a set and `namespace:remove-ip-allowlist` for a delete. A refused request
writes a refusal entry with the action of the request, for example
`collection:read`. A request that the installation list refuses writes an
`installation:deny-ip-allowlist` entry. The entry has the kind `security`, the
outcome `denied`, the scope that refused and the client address. The server
limits these entries: it writes one entry for each scope and client address in
each window. The next entry for that address, or the entry at shutdown, gives
the count of the further refusals. This limit has its own table, so many
client addresses do not change the limit of other denials. The limit applies to the entry only. Each
refused request gets the same 403 answer. Read the entries in the
[audit log](audit-log.md).

If the audit entry of a change cannot be written, the change does not happen.

## Lock-out recovery

The installation list is checked before every credential. Use an address that
you control in the installation list. If the list refuses every client, send
the `PATCH` that sets `ipAllowlist.enabled` to `false` from a client in the
list, or from a client that you add to the list first. Without such a client,
restart the server with `--ip-allowlists=false`. The lock turns the lists off,
and the stored lists stay. Set a list that has your address. Then start without
the option, or with `--ip-allowlists=true`. For the steps, read
[the switch and its lock](#the-switch-and-its-lock).

To change a namespace list, use an authorized session from an address in
both lists. If you have no such address, restart the server on the host
with `--ip-allowlists=false`. This turns off all IP checks for these lists.
Restrict network access during recovery. Change or delete the namespace
list with an authorized session. Then restart with the previous switch
configuration and check access from an allowed address.

The [security model](../explanation/security-model.md) describes the recovery
in more detail.

## Limits

While a namespace has an active list, the server does not redact the stored plans
and the job logs of that namespace at the end of their retention period. The
server has no client address for its own runs, so the list refuses them. See
[How long plans and logs stay](jobs.md#how-long-plans-and-logs-stay).

A namespace list holds at most 64 entries. The server also reads the
namespaces that have a list, in one read of at most 1000 namespaces. This
limit is a [code rule](../reference/code-rules.md#ip-allowlists): no grant or
setting changes it, and the API does not show it yet.

The server reads the namespaces that have a list for each list request of a
principal whose grant covers every object, so that the list can leave out the
namespaces that refuse the client address. When more than 1000 namespaces have
a list, the read fails with the error
`ipallow: too many namespaces have an IP allowlist`. The server fails closed:
each list request of such a principal answers `500`, and the server log names
the error. A request on one object still works. To end the refusal, delete the
lists that you do not need until 1000 namespaces or fewer have a list.

## Errors

| Code | Status | Meaning |
| --- | --- | --- |
| `access.ip-not-allowed` | `403` | The client address is not in the installation list, in the list of the namespace or in the list of the access token. For the installation list, the message names the scope `installation`, and for the token list the scope `token`. |
| `ip-allowlist.empty-list` | `400` | The change leaves the lists on with an installation list that is empty or does not decode. The message names `ipAllowlist.installation`. |
| `ip-allowlist.caller-not-listed` | `400` | The change leaves the lists on with an installation list that does not hold the address of the caller. The address is the one that the gate checks. |
| `ip-allowlist.invalid-cidr` | `400` | An entry of a list is not a CIDR or an address, or the list holds more than 64 entries. The message names the entry. |
| `ip-allowlist.widen-refused` | `403` | A request made with an access token would widen or delete the list of that same token. The list stays. |
| `mfa.fresh-step-required` | `403` | The change needs a fresh sign-in. |
| `access.denied` | `403` | The caller does not hold the action. |

A namespace list body that is not one JSON object with `cidrs` gets `400` with
no `errorCode`. A `PUT` with the feature off gets `409` with the
message that names the `--ip-allowlists` setting. It has no `errorCode` either.
