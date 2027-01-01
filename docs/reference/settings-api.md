# Settings API

A setting is one named value that changes how the server works. The installation
has one settings resource, and each namespace has one. The resource shows each
declared setting with its effective value and the source of that value. It
also changes the values that the database layer holds. The console uses these
routes. A script can use them too.

The paths of the API start with `/api/dustpan/v1`.

## Paths

| Method and path | Action | Object | Answer |
| --- | --- | --- | --- |
| `GET /settings` | `server:read-settings` | The installation | Each setting of the installation |
| `PATCH /settings` | `server:manage-settings` | The installation | Each setting after the change |
| `GET /namespaces/{namespace}/settings` | `namespace:read-settings` | The namespace | Each setting of the namespace |
| `PATCH /namespaces/{namespace}/settings` | `namespace:manage-settings` | The namespace | Each setting after the change |
| `GET /namespaces/{namespace}/settings/ip-allowlist` | `namespace:read-settings` and `namespace:manage-ip-allowlist` | The namespace | The settings `ipAllowlist.*` of the namespace |
| `PATCH /namespaces/{namespace}/settings/ip-allowlist` | `namespace:manage-settings` and `namespace:manage-ip-allowlist` | The namespace | The settings `ipAllowlist.*` after the change |

The view `/namespaces/{namespace}/settings/ip-allowlist` reads and changes
the settings resource of the namespace: the same revision, `ETag`, audit entry
and rules. It shows and takes only the settings whose key starts with
`ipAllowlist.`. A `PATCH` of the view that names another key answers `400`
`settings.key-unknown` and changes nothing.

The `installation-operator` role holds the two actions of the installation.
The `admin` role holds the two actions of a namespace. The `site-administrator`
role holds all four actions, and the `account-administrator` role holds the two
actions of a namespace. No other built-in role holds them. A custom role can
hold them.

## Where a value comes from

The server takes the effective value of a setting from the first layer that
sets it:

1. A flag, an environment variable or the configuration file. These form the
   static layer. A flag wins over a variable, and a variable wins over the
   file.
2. The database layer. This is the value that `PATCH` stores.
3. The default of the setting.

A setting that the static layer sets is locked. The API cannot set it. A
namespace has no static layer.

## The resource

```json
{
  "revision": 3,
  "settings": [
    {
      "key": "branding.preset",
      "scope": "installation",
      "kind": "string",
      "value": "high-contrast",
      "default": "",
      "source": "database",
      "locked": false,
      "lockedBy": "",
      "shadowed": false,
      "ignoredReason": "",
      "databaseValue": "high-contrast",
      "apply": "live",
      "secret": false,
      "set": true,
      "databaseLayer": true,
      "mayReduceSecurity": false,
      "description": "The name of the branding preset of the installation. Empty means the standard palette."
    }
  ]
}
```

The settings are in key order.

| Field | Meaning |
| --- | --- |
| `key` | The name of the setting |
| `scope` | `installation` or `namespace` |
| `kind` | `string`, `bool` or `int`. The kind says if `value` is a string, a boolean or a whole number. |
| `value` | The effective value. It is `set` or `not set` for a file path and `set` for a text that the server did not check |
| `default` | The value that the setting has when no layer sets it |
| `source` | The layer of the effective value: `flag`, `env`, `file`, `database` or `default` |
| `locked` | `true` when the API cannot set the key |
| `lockedBy` | Why the key is locked: the flag, the variable or the file key that sets it. For a setting that only the static layer can set, it says so. |
| `shadowed` | `true` when the key is locked and the database layer also holds a value. The static value wins. |
| `ignoredReason` | Why the server does not read the stored value, or an empty string. For example, another version stored a value that this version refuses. The key then has its static value or its default. When the key has a database layer, send `null` to delete the stored value. |
| `databaseValue` | The value in the database layer, or `null` |
| `apply` | `live` when a new value takes effect with no restart. `restart` when it takes effect at the next start. |
| `secret` | `true` when the value is a secret |
| `set` | For a secret, `true` when a value exists. For another setting, `true`. |
| `databaseLayer` | `true` when the database layer can hold a value |
| `mayReduceSecurity` | `true` when a change of the setting can make the installation less secure. See [A change that reduces security](#a-change-that-reduces-security). |
| `description` | A short text |

A secret never shows its value, its default or a database value. These fields
are `null`. The `set` field says if the secret has a value. No answer, log
line or audit entry holds the text of a secret. A setting that holds a file
path shows `set` or `not set` and no path. A text that the server did not
check shows `set` too. The `source` field gives its layer.

The settings that the server reads from the static layer at start, for
example `listen` and `database`, are in the resource too. They have no
database layer. They show where their value comes from. A `PATCH` of one of
them answers 409. See [Configuration](configuration.md) for the flags and the
variables.

A namespace answer also shows the [IP allowlist lock](../guides/ip-allowlists.md#the-switch-and-its-lock)
when the operator sets it. This row has installation scope, `source: static`
and `databaseLayer: false`. It has no namespace value to edit or delete:
a namespace `PATCH` that names it answers 400 `settings.key-unknown`, not
409, and writes one failure entry in the namespace audit log.
The installation answer keeps the exact source. When a restart adds, changes or
clears the lock, each namespace revision increases by one. A restart
with the same lock leaves the revision unchanged.

### Limits of the sign-in

`GET /settings` of the installation has two more fields. No setting holds these
values, so `PATCH` does not change them, and its answer does not have the fields.

```json
{
  "clientAddress": {
    "untrustedForwarder": { "lastSeenAt": "2026-12-22T08:00:00Z", "peer": "10.0.0.5" },
    "trustedProxyHeader": "x-forwarded-for",
    "trustedProxies": ["10.1.0.0/16"]
  },
  "passkeySignInLimits": {
    "starts": 30,
    "startRefillSeconds": 2,
    "startDelaySeconds": 1,
    "failures": 20,
    "failureWindowSeconds": 900,
    "lookupsAtOnce": 8,
    "lookupsAtOnceOfServer": 16,
    "waitingFinishes": 1000,
    "waitingFinishesOfServer": 4000,
    "breakGlassReloadSeconds": 60,
    "checksAtOnceOfServer": 2,
    "breakGlassChecksAtOnceOfServer": 1,
    "checkWaitSeconds": 5,
    "usedChallengesOfServer": 10000
  }
}
```

`clientAddress` shows how the server finds the address of a client:

| Field | Meaning |
| --- | --- |
| `untrustedForwarder` | The last request with the header `X-Forwarded-For` or `Forwarded` from a peer that is not a trusted proxy: the time and the address of the peer. `null` when the process that answers got no such request. The server may see all clients of that peer as one address. Each client can send such a header, so the field proves nothing. It shows only the last peer, so read it more than one time: another client can hide your proxy. It never holds the value of the header |
| `trustedProxyHeader` | The header that the server reads from a trusted proxy |
| `trustedProxies` | The trusted proxies, from `--trusted-proxies` |

`passkeySignInLimits` holds the limits of the
[sign-in with a passkey](passkeys-api.md#limits-of-the-source-address). It is `null`
when the server has no passkeys. A limit is for one source address, unless its
name ends with `OfServer`: then it is for one server process.

| Field | Meaning |
| --- | --- |
| `starts` | The starts before the server slows the address |
| `startRefillSeconds` | The time after which one more start comes back |
| `startDelaySeconds` | The wait of a slowed start |
| `failures` | The failed finishes before a finish with no valid challenge gets 429 |
| `failureWindowSeconds` | The time that the failures count |
| `lookupsAtOnce` | The lookups of a passkey at the same time |
| `lookupsAtOnceOfServer` | The lookups of all addresses at the same time |
| `waitingFinishes` | The finishes that the server holds at the same time. One more gets 503 |
| `waitingFinishesOfServer` | The finishes of all addresses that the server holds at the same time. All of them together use about 300 MB: see [Memory during a flood of passkey sign-ins](../guides/architecture-and-sizing.md#memory-during-a-flood-of-passkey-sign-ins) |
| `breakGlassReloadSeconds` | The time between two loads of the break-glass passkeys that have a queue of their own |
| `checksAtOnceOfServer` | The checks of a response at the same time |
| `breakGlassChecksAtOnceOfServer` | The checks for break-glass accounts at the same time. They have their own places |
| `checkWaitSeconds` | The longest wait for a check |
| `usedChallengesOfServer` | The used challenges that the process keeps in memory |

## Revision and ETag

The resource of a scope has one revision. The revision changes:

- at each change of a database value,
- at a start or a reload of the configuration file that changes an effective
  value or a source in the static layer.

`GET` and `PATCH` answer with the `ETag` header. It holds the revision in
quotes. A scope that never changed has the revision `"0"`.

## Change settings

`PATCH` takes a JSON merge patch. Send the header
`Content-Type: application/merge-patch+json` and the header `If-Match` with the
`ETag` of your last read.

- A member of the object names a setting. A string, a boolean or a whole
  number sets the database value. `null` deletes the database value, and the
  effective value goes back to the default or to the static value.
- A setting that the body leaves out keeps its value.
- All members change, or none do.
- A body that names a key two times answers 400. So does a body that is not one
  JSON object, and a member that is an object or a list.
- A body over 16384 bytes answers 413. Any other `Content-Type` answers 415.
- A request with no `If-Match` header answers 428. A header that is not one
  revision in quotes answers 400. A weak tag, for example `W/"3"`, never
  matches, so it answers 412.
- When the revision is not the current one, the server answers 412 and changes
  nothing. Read the resource again.

A patch that changes no database value answers 200 with the resource. It does
not change the revision, and it writes no audit entry.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -i "$SERVER/api/dustpan/v1/settings" -H @-
# ETag: "3"

printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X PATCH "$SERVER/api/dustpan/v1/settings" \
  -H @- \
  -H "Content-Type: application/merge-patch+json" \
  -H 'If-Match: "3"' \
  -d '{"branding.preset": "high-contrast"}'
```

### Locked settings

A `PATCH` that sets a key that the static layer sets answers 409 with
`settings.locked`. The answer names the key and the layer in `errorArgs`, and
it changes no key. A `PATCH` of a key that only the static layer can set
answers 409 with `settings.static-only`. This includes every secret.

A `null` for a locked key is allowed. It deletes the database value that the
static value hides, and the key shows `shadowed: false` afterward.

### A change that reduces security

The setting description says if a change of the setting can reduce security,
for example turning a protection off or making a limit longer. A change that
reduces security needs a fresh authentication. When one member of a patch
reduces security, the whole patch needs it.

- A console session needs a sign-in within the freshness window of the session
  policy. An older sign-in answers 401 with the path of a new sign-in.
- A request with an access token can never give a fresh authentication. It
  answers 403 with `mfa.fresh-step-required` and changes nothing. Make the
  change in the console.
- An installation with no console sign-in has no step to ask for. The change
  needs none, with one exception. A change of `freshAuthEnabled` from on to off
  answers 403 with `mfa.fresh-step-required`. The same applies to a delete of
  its database value `true` under a lock to on. To turn the setting off, start
  the server with `--fresh-auth-enabled=false`.

A change that does not reduce security works with an access token.

## Audit

Each change of a database value writes one audit entry. The entry has the kind
`change` and the action of the route (`server:manage-settings` or
`namespace:manage-settings`). The scope is `@server` for the installation and the
namespace for a namespace. One `PATCH` writes one entry, with one change for
each key. A change holds the key, the effective value before and after, the
layer of the new value, and `takesEffect` when the new value needs a restart.
A secret shows only `not set`.
A `null` for a locked key changes no effective value. Its change shows the database value that goes away, `not set` as the new value, and the layer `database`.

A request that the server refuses because of its content writes one entry with
the outcome `failure`. A stale revision changes nothing and writes no entry.

## Errors

An error has the fields `code` (the HTTP status), `message` and `errorCode`.

| Status | `errorCode` | When |
| --- | --- | --- |
| 400 | `settings.patch-invalid` | The body is not one JSON object of settings |
| 400 | `settings.key-unknown` | The scope does not declare a key of the body |
| 400 | `settings.value-invalid` | A value does not fit the kind or the rules of its setting. `errorArgs.key` names the key. |
| 400 | `request.if-match-invalid` | `If-Match` is not one revision in quotes |
| 401 | | No valid token, or the sign-in of the session is too old for this change |
| 403 | `access.denied` | The caller lacks the action |
| 403 | `mfa.fresh-step-required` | The change reduces security and the request has an access token, or the change turns `freshAuthEnabled` off and the installation has no console sign-in |
| 404 | `namespace.not-found` | The namespace does not exist |
| 409 | `settings.locked` | The static layer sets the key. `errorArgs.key` and `errorArgs.source` name them. |
| 409 | `settings.static-only` | Only the static layer can set the key. `errorArgs.key` names it. |
| 412 | `settings.revision-stale` | The revision changed since your read |
| 413 | `request.body-too-large` | The body is over 16384 bytes |
| 415 | `request.content-type-unsupported` | The `Content-Type` is not the merge patch type |
| 428 | `request.precondition-required` | The request has no `If-Match` header |
| 501 | `settings.unavailable` | The store of the server keeps no settings |

## Settings of the installation

The server declares two settings that the database layer holds. Each other
setting of the installation is read-only: the static layer sets it, or the
server sets it itself.

| Key | Kind | Default | Apply | Meaning |
| --- | --- | --- | --- | --- |
| `access.installationGrantsReachNamespaces` | `bool` | `true` | `live` | Let a grant on the installation (`@server`) give its role actions inside each namespace. With `false`, a grant on `@server` gives only the operator actions, and an action inside a namespace needs a grant on that namespace. A change from `false` to `true` counts as a change that reduces security. See [Roles and grants](../guides/roles-and-grants.md#grants-on-the-installation-and-namespaces). |
| `accessReview.collectionUnitCap` | `int` | 10000 | `live` | The largest count of units that the export of a collection reads. The server refuses an export over it, and refuses a value outside 1 to 100000. A raise counts as a change that reduces security. |
| `branding.preset` | `string` | empty | `live` | The name of the branding preset of the installation. A name of lower-case letters, digits and hyphens, at most 32 characters. Empty means the standard palette. |
| `decisionRecords.retentionHours` | `int` | `0` | `live` | The hours that the server keeps decision records: `0` keeps them forever, or a whole number from 24 to 87600. The setting never deletes an audit entry. The retention sweep deletes the decision records that are older than the period, about once an hour. A change to a shorter period, or from `0` to a period, counts as a change that reduces security. See [Decision record retention](../guides/decision-record-retention.md). |
| `egress.allowPlainConnections` | `bool` | `false` | `live` | Allow LDAP and SMTP connections with no TLS. An LDAP bind or an SMTP login then sends its password with no encryption. |
| `registry.pluginURLClockSkewSeconds` | `int` | `60` | `restart` | The difference in seconds between the clocks of two servers that a download with a signed plugin URL accepts. |
| `registry.pluginURLValiditySeconds` | `int` | `300` | `restart` | The seconds that a signed download URL of a Pulumi plugin is valid after its issue. See [Pulumi plugins](../registry/pulumi-plugins.md#install-with-the-pulumi-cli). |
| `server.drainPeriod` | `string` | `10s` | `restart` | The time between the stop signal and the start of the shutdown. In it, the route `/health/ready` answers 503 to a GET request. The server serves all other requests, so a load balancer takes the instance out of its pool. |
| `stack.supersededGraceMinutes` | `int` | `60` | `live` | The minutes that a Pulumi checkpoint blob that a later save replaced stays before the sweep deletes it: a whole number from 60 to 10080. The sweep reads the value at each run, about every 15 minutes. A change to a shorter period counts as a change that reduces security. See [Superseded checkpoint grace period](../guides/superseded-checkpoint-grace.md). |

The flag `--branding-preset`, the variable `DUSTPAN_BRANDING_PRESET` and the
key `branding.preset` of the configuration file set it from the static layer
and lock it.

The server sets `server.drainPeriod` itself: no flag, variable or file key
sets it, and its value is the drain that the server runs with. A `PATCH` of
it answers 409 with `settings.static-only`. The same is true for
`registry.pluginURLClockSkewSeconds` and `registry.pluginURLValiditySeconds`,
which show the fixed times of the signed plugin URLs.

The flag `--allow-plain-connections`, the variable
`DUSTPAN_ALLOW_PLAIN_CONNECTIONS` and the key
`egress.allowPlainConnections` of the configuration file set it from the
static layer and lock it.

## Settings of a namespace

The database layer holds each setting of a namespace.

| Key | Kind | Default | Apply | Meaning |
| --- | --- | --- | --- | --- |
| `ipAllowlist.namespace` | `string` | empty | `live` | The IP allowlist of the namespace: at most 64 CIDRs or addresses, joined with a comma, and at most 4096 bytes. An empty value is refused: send `null` to delete the list. While the list is active, the server does not redact its plans and job logs at the end of their retention period. A read and a change also need `namespace:manage-ip-allowlist` on the namespace. A delete, or a list that lets in an address that the old list did not let in, counts as a change that reduces security. See [IP allowlists](../guides/ip-allowlists.md#set-the-list-of-a-namespace). |

### Bounds of the state facts

The server reads the state in the body of some writes to give the gates the
facts `state.resources` and `state.removed`. It declares each bound of that
read as a read-only setting. The source is `default`, and a `PATCH` of one
answers 409 with `settings.static-only`.

| Key | Kind | Default | Apply | Meaning |
| --- | --- | --- | --- | --- |
| `gates.stateFacts.maxBytes` | `int` | `33554432` | `restart` | The largest state, in bytes, that the server reads of an OpenTofu workspace to give the gates the state facts of a write. It is the bound of one state version, so `--max-state-bytes` changes it too. A larger state is refused. |
| `gates.stateFacts.maxCheckpointBytes` | `int` | `33554432` | `restart` | The largest Pulumi checkpoint, in bytes, that the server reads for the state facts. It is the bound of one checkpoint. A larger one is refused. |
| `gates.stateFacts.maxDepth` | `int` | `100` | `restart` | The deepest nesting of a written state that the server reads for the state facts. A deeper state is refused. |
| `gates.stateFacts.maxInstances` | `int` | `100000` | `restart` | The most resource instances of an OpenTofu state, or resources of a Pulumi state, that the server counts for the state facts. A state with more is refused. |
| `gates.stateFacts.maxRemoved` | `int` | `10000` | `restart` | The most addresses or URNs that `state.removed` can hold for one write. A write above it is refused. |
| `gates.stateFacts.maxRemovedBytes` | `int` | `131072` | `restart` | The largest total size, in bytes, of the addresses or URNs in `state.removed` for one write. A write above it is refused. |
| `gates.stateFacts.readTimeout` | `string` | `30s` | `restart` | The longest time that the server reads the body of a written state for the state facts. |

### Grace period of item key blobs

The [orphan cleanup of item keys](../guides/s3-blobs.md#item-key-blobs-and-clocks)
uses a fixed time. The server declares it as a read-only setting. The source is
`default`, and a `PATCH` answers 409 with `settings.static-only`.

| Key | Kind | Default | Apply | Meaning |
| --- | --- | --- | --- | --- |
| `itemKeys.orphanGrace` | `string` | `24h0m0s` | `restart` | How old an item key blob with no record must be before the schedule `secret.item-key-cleanup` deletes it. |

### Bounds of a PostgreSQL store

A server over a PostgreSQL store declares each bound of its code as a
read-only setting. The value is a Go duration, the source is `default`, and a
`PATCH` of one answers 409 with `settings.static-only`. A server over a
SQLite store declares none of these settings.

| Key | Kind | Default | Apply | Meaning |
| --- | --- | --- | --- | --- |
| `database.postgres.statementTimeout` | `string` | `25s` | `restart` | The statement timeout of each connection of the PostgreSQL store. |
| `database.postgres.idleInTransactionTimeout` | `string` | `1m0s` | `restart` | The idle-in-transaction timeout of each connection of the PostgreSQL store. |
| `database.postgres.fencedWriteTimeout` | `string` | `20s` | `restart` | The longest time that a write keeps a namespace in the PostgreSQL store, from the moment that the write holds the namespace. |
| `database.postgres.clientConnectionCheckInterval` | `string` | `5s` | `restart` | The interval at which the PostgreSQL server checks that a client of a connection of the store is still there. |
| `database.postgres.backup.statementTimeout` | `string` | `1h0m0s` | `restart` | The statement timeout of a backup, a restore and the copy of the rows of a backup in the PostgreSQL store. |
| `database.postgres.backup.idleInTransactionTimeout` | `string` | `15m0s` | `restart` | The idle-in-transaction timeout of a backup, a restore and the copy of the rows of a backup in the PostgreSQL store. |
| `database.postgres.schemaChange.statementTimeout` | `string` | `10m0s` | `restart` | The statement timeout of the creation and the removal of a staging schema in the PostgreSQL store. |
| `database.postgres.schemaChange.idleInTransactionTimeout` | `string` | `1m0s` | `restart` | The idle-in-transaction timeout of the creation and the removal of a staging schema in the PostgreSQL store. |
| `database.postgres.migration.timeout` | `string` | `15m0s` | `restart` | The statement timeout and the idle-in-transaction timeout of the migration transaction of the PostgreSQL store. |

### Transport of a PostgreSQL store

A server over a PostgreSQL store also declares the read-only setting
`database.postgres.tlsMode`. Its value is the transport of the connection to
the database: the weakest mode of the hosts of the database URL. The source
is `default`, and a `PATCH` answers 409 with `settings.static-only`. The value
names no host, user or password, so a reviewer sees the transport without
access to the URL.

| Key | Kind | Value | Apply | Meaning |
| --- | --- | --- | --- | --- |
| `database.postgres.tlsMode` | `string` | `verify-full`, `verify-ca`, `require`, `unix-socket` or `disable` | `restart` | The transport of the connection to the PostgreSQL store. Only `verify-full` verifies the server. |

The static setting `database.allowInsecureTransport`
(`--allow-insecure-database`, `DUSTPAN_ALLOW_INSECURE_DATABASE`) lets the
server start with a mode below `verify-full`. The resource shows its
effective value and its source, with `locked: true` and
`mayReduceSecurity: true`. A `PATCH` of it answers 409 with
`settings.locked` or `settings.static-only`. See
[TLS versions](tls.md#postgresql-transport).
