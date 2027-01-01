# Session keys

This guide shows how to read the session key ring of an installation, how to
set the rotation period, how to end each session and each signed URL at once,
and what to do after a restore or when a server does not start.

To try the examples locally, [start a local server](local-server.md) and use
`$SERVER` in place of `https://dustpan.example.com`.

The server seals each console session cookie with a session key. The keys are
a ring of versions. Each version is a random 256-bit key. The key-encryption
key wraps each version, and the database keeps only the wrapped form. Each
server instance reads the ring from the database at the start and again each
minute.

The examples use a token in `$TOKEN` and the host `dustpan.example.com`. Each
route needs the action `server:manage-sign-in` on the installation.

## Read the ring

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  https://dustpan.example.com/api/dustpan/v1/session-keys
```

The answer is `200` with each version that is not retired, newest first, the
effective rotation values of the instance that answered, and the purpose
labels:

```json
{
  "keys": [
    {"id": "sk-…", "state": "sealing", "createdAt": "…", "sealsFrom": "…"},
    {"id": "sk-…", "state": "superseded", "createdAt": "…", "sealsFrom": "…",
     "sealsUntil": "…", "retiresAt": "…"}
  ],
  "rotation": {
    "periodDays": 30, "periodLayer": "default", "nextRotationAt": "…",
    "sealCountLimit": 134217728, "sealCountInstance": 1042,
    "sealDelaySeconds": 300, "reloadIntervalSeconds": 60,
    "onDemandReloadMinSeconds": 10, "retireAfterSeconds": 604860,
    "sealToRetireSeconds": 604800, "staleAfterSeconds": 300, "lastReloadAt": "…"
  },
  "purposes": ["opendustpan plugin-download-url v1", "opendustpan registry-file-url v1"]
}
```

The answer never holds a key, a wrapped key or the ID of the key-encryption
key.

The state of a version is one of these:

- `opening`: the version opens cookies, and it does not seal yet. A new
  version seals 300 seconds (`sealDelaySeconds`) after its creation, so each
  instance reads it before the first cookie that names it.
- `sealing`: the version seals each new cookie.
- `superseded`: a newer version seals. The version still opens cookies until
  `retiresAt`.

A token without `server:manage-sign-in` gets `403` with the code
`access.denied`, and the audit log records the refusal.
`GET /api/dustpan/v1/me/grants` shows the grants of the caller.

## How the ring rotates

The server adds a version at these times. Each add writes the audit entry
`session:key-added` with its cause:

- At the first start, when the database holds no version. The cause is
  `first-start`, and the version seals at once.
  When several instances start at the same time, one of them makes the version
  and the others use it. An instance with a different key-encryption key stops
  with the error of [A server that does not start](#a-server-that-does-not-start).
- When the version that seals is older than the rotation period. The cause is
  `period`.
- When one instance made 134217728 seals (`sealCountLimit`) with the version
  that seals. The cause is `seal-count`.
- When the database holds no version while the server runs, for example after
  a restore. The cause is `restore`, and the version seals at once.

In maintenance mode, the server adds no version. A rotation that is due waits,
and the current version continues to seal. The server writes one log line about
the wait and rotates after the mode ends. The retirement of a superseded
version waits in the same way, with its own log line, and the server does not
use this version in that time. A request to rotate in the mode answers 503.

A superseded version retires 604860 seconds (`retireAfterSeconds`) after the
next version starts to seal: the longest maximum length of a session (7 days)
and one reload interval. The server writes `session:key-retired` with the
cause `superseded`. An instance stops opening the version at that time, also
when the write of the retirement fails. The next reload writes it again.

An instance that cannot read the database for more than 300 seconds
(`staleAfterSeconds`) refuses each seal and each open until a read succeeds.
It cannot see a retirement or a restore, so it does not use what it holds.

## Set the rotation period

The setting `session.keyRotationDays` holds the period in days: a whole number
from 1 to 30. The default is 30. Read the settings resource and note the
`revision` for `If-Match`:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -si -H @- \
  https://dustpan.example.com/api/dustpan/v1/settings
```

Set a shorter period:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -si -X PATCH -H @- \
  -H "Content-Type: application/merge-patch+json" \
  -H 'If-Match: "3"' \
  -d '{"session.keyRotationDays":7}' \
  https://dustpan.example.com/api/dustpan/v1/settings
```

A value outside 1 to 30 gets `400` with the code `settings.value-invalid` and
changes nothing. Each instance uses the new value at its next reload. The read
of the ring shows the value in `rotation.periodDays` and its layer in
`rotation.periodLayer`.

## Rotate now

Add a version that seals after 300 seconds. Each session continues:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Content-Type: application/json" \
  -d '{"reason":"routine rotation"}' \
  https://dustpan.example.com/api/dustpan/v1/session-keys/rotate
```

The reason is 1 to 500 characters. A missing or longer reason gets `400` with
the code `session.reason-required`. The answer is `200` with the ring. The
audit log records `session:keys-rotated` with the reason.

## End each session and each signed URL

Use `retireAll` when you think that a key or a cookie left the installation:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Content-Type: application/json" \
  -d '{"reason":"a database copy was lost","retireAll":true}' \
  https://dustpan.example.com/api/dustpan/v1/session-keys/rotate
```

The server adds a version that seals at once and retires each earlier
version. Each session cookie and each signed URL of an earlier version stops
working at once on the instance that answered, and within one reload interval
(60 seconds) on each other instance. Each person signs in again. The audit log
records `session:keys-rotated` and `session:key-retired` with the cause
`retire-all`.

When the installation requires a fresh step (the setting `freshAuthEnabled`),
`retireAll` needs one. A request without the step gets `403` with the code
`mfa.fresh-step-required`, and the ring does not change. A rotation without
`retireAll` needs no fresh step.

## Purpose keys

The ring also gives purpose keys. A purpose key comes from one version of the
ring and works for one purpose only. The server computes it in memory and
never stores it. The installation has two purposes:

| Label | Use | What ends it |
| --- | --- | --- |
| `opendustpan plugin-download-url v1` | The signed download URL of a Pulumi plugin | The retirement of its version, `retireAll`, or a restore |
| `opendustpan registry-file-url v1` | The signed addresses of the files of the OpenTofu registry: a provider file, a mirror file and a module archive | The retirement of its version, `retireAll`, or a restore |

A value of a purpose stays valid for a shorter time than 604800 seconds
(`sealToRetireSeconds`), so a normal rotation never ends it early.
`retireAll` and a restore end each value at once.

## After a restore

A backup holds no session key version. A restore through the backup feature
empties the ring. At the next reload, one instance stores a new version with
the cause `restore`. The other instances read that same version. Each signed
URL ends. The restore also ends each session in the transaction that swaps
in the backup.

When the instances have different key-encryption keys, the first new version
is wrapped with the key of one of them. An instance with another key stops at
its next start. Until then it refuses each rotation, and it refuses each
session at the latest 300 seconds (`staleAfterSeconds`) after its last read.

When the installation is in maintenance mode, the ring stays empty until the
mode ends. A server that starts in this time starts with no session key and
writes this log line:

```text
the installation is in maintenance mode and has no session key: the server seals no cookie and signs no URL, and it makes a session key after maintenance mode ends
```

Until the installation has a session key:

- The read of the ring answers 200 with an empty `keys` list.
- No session cookie opens and no person can sign in to the console. A request
  that needs a fresh step is refused.
- The download document and the files of the OpenTofu registry, and the
  download address of a Pulumi plugin, answer 503. A signed address from
  before the restore answers 403.
- An access token works. Leave maintenance mode with one:

```sh
curl -s -X POST -H "Authorization: Bearer $TOKEN" \
  https://dustpan.example.com/api/dustpan/v1/maintenance/leave
```

The leave needs the action `server:maintenance`. It needs no session and no
fresh step. If you have no token, restart the server with a new value of
`DUSTPAN_ADMIN_TOKEN`, or with a new token in the file that
`DUSTPAN_ADMIN_TOKEN_FILE` names. Then use this bootstrap admin token as
`$TOKEN`. After the leave, the server makes one version within one reload
interval, with no restart. All instances use the same version.

A restore of the database outside the backup feature, for example from a
snapshot of the volume or a restore to a point in time, brings back the ring
of that time. The failover versions go back too, so the database can accept a
write of an old server or an old runner.

Before you restore the database, end each `tofu` and `pulumi` command, then
stop every runner, then stop every server. Run `retireAll` after the restore.
See [Before you put a database back outside the backup feature](backup-restore-upgrade.md#before-you-put-a-database-back-outside-the-backup-feature).

## A server that does not start

The server does not start when a stored version does not unwrap with the
key-encryption key. The log line names the key ID and the ID of the
key-encryption key that wrapped it, never the key:

```text
session key sk-… does not unwrap with key-encryption key builtin-…: start the server with the key-encryption key that wrapped it
```

Start the server with the key-encryption key that wrapped the ring. When that
key is not available, restore a backup through the backup feature: the restore makes a
new ring.
