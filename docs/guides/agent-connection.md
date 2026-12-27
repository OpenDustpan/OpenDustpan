# Document the model connection

This guide shows how to store the key of a model as a secret item, rotate
it, read the connection document, replace the egress allowlist, and
disconnect again.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A secret item holds one credential of the scope `@server`, sealed at rest.
The connection document holds references such as `itm-abc1`, never values.
No route answers a value. No route writes a connection document yet: this
page covers the routes that store, read and delete.

Use the token of a person with the role `installation-operator` or
`site-administrator` on the installation. To make one, see
[Make a personal token](access-tokens.md#make-a-personal-token). Each route below needs its action on
`@server`, and both roles hold these actions.

## The routes

| Route | Action | Use |
| --- | --- | --- |
| `POST /api/agent/secrets` | `server:manage-agent` | Store a key. Answers 201 with the reference, the name and the time. |
| `GET /api/agent/secrets` | `server:manage-agent` | Read the items, newest first, with metadata only and no value. |
| `PUT /api/agent/secrets/{ref}` | `server:manage-agent` | Replace the value of one item, for example to rotate a key. |
| `DELETE /api/agent/secrets/{ref}` | `server:manage-agent` | Delete one item. Answers 409 while a stored document refers to it. |
| `GET /api/agent/connection` | `server:manage-agent` | Read the current document with references only and its version. Answers 404 when no document exists. |
| `DELETE /api/agent/connection` | `server:manage-agent` | Disconnect: delete the current document, each pending document and the reference rows in one transaction. |
| `GET /api/agent/formats` | `server:manage-agent` | Read the wire formats that a document can name. |
| `GET /api/server/egress-allowlist` | `server:manage-settings` | Read the egress allowlist of the installation. |
| `PUT /api/server/egress-allowlist` | `server:manage-settings` | Replace the egress allowlist. |

## Store a key

Send the name and the value. The value is at most 16 KiB.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X POST -H @- -H "Content-Type: application/json" \
  -d '{"name":"openai-key","value":"<the key>"}' \
  "$SERVER/api/agent/secrets"
```

The answer holds `ref`, `name` and `createdAt`, and no value:

```
{"ref":"itm-abc1","name":"openai-key","createdAt":"2026-11-25T12:00:00Z"}
```

Keep the reference. The document names the key by this reference only.

## Rotate a key

Send the new value to the reference. The answer holds the metadata with
the new time.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X PUT -H @- -H "Content-Type: application/json" \
  -d '{"value":"<the new key>"}' \
  "$SERVER/api/agent/secrets/itm-abc1"
```

## Read the items

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SERVER/api/agent/secrets"
```

The answer holds `secrets`: the reference, the name and the time of each
item, newest first, and no value.

## Read the connection document

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SERVER/api/agent/connection"
```

The answer holds `document` and `version`. The document holds references
only. A new installation answers 404 with the code
`agent-connection.not-connected`: no default model, provider, base URL or
credential exists.

## Read the formats

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SERVER/api/agent/formats"
```

The answer is an object with one key, `formats`, that holds the list of the
wire formats that a document can name:

```
{"formats":["chat-completions","messages"]}
```

## Replace the egress allowlist

The allowlist holds host names and CIDR rules for the model calls. A rule
never opens an always-denied range such as link-local or a cloud metadata
address, whatever the list says. A loopback address passes only with a CIDR
rule that names the range and the port of the model server. Send the whole list: a change
replaces the stored list.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SERVER/api/server/egress-allowlist"
```

A new installation answers `{"hosts":[],"cidrs":[]}`.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X PUT -H @- -H "Content-Type: application/json" \
  -d '{"hosts":["models.example.com"],"cidrs":[{"cidr":"10.0.0.0/8","port":443,"http":false}]}' \
  "$SERVER/api/server/egress-allowlist"
```

The answer holds the stored list.

## Disconnect and delete

Disconnect first. It deletes the current document, each pending document
and the reference rows in one transaction. It answers 204. When the server
holds no document, it answers 404 with the code
`agent-connection.not-connected`, and the item has no reference to delete.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X DELETE -H @- "$SERVER/api/agent/connection"
```

Then delete the item.

```
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X DELETE -H @- "$SERVER/api/agent/secrets/itm-abc1"
```

A delete while a stored document refers to the item answers 409 with the
code `agent-connection.secret-in-use`, and the item stays. Disconnect with
`DELETE /api/agent/connection` first, then delete it.

## The agent HMAC key

The installation holds one agent HMAC key. It is a random key of 32 bytes,
sealed with an installation key. No route reads, changes or lists it.

The server makes the key at the first start that can write, and writes the
audit entry `agent:hmac-key:create` with the subject `@server` in the scope of
the server. Each later start opens the stored key and does not change it.

| At the start | What the server does |
| --- | --- |
| No key, production | It makes the key. |
| No key, maintenance mode | It starts, and logs a warning. The next start after maintenance mode ends makes the key. |
| No key, `opendustpan dev` | It starts, and logs that it makes no key. So a backup of a new trial server does not depend on the key of `dev`. |
| A key that does not open | It stops, and the error names the cause. |
| A key that does not open, maintenance mode | It starts, and logs an error with the cause, so that you can restore a backup. |

The error starts with `cannot initialize the agent HMAC key` and ends with
the cause:

| Cause | What to check |
| --- | --- |
| `the read of the stored key or of its installation key failed` | The database and its log, and the key wrapper. |
| `the stored key is not valid` | The table `agent_hmac_key`. |
| `the installation key does not open the stored key` | The key-encryption key, and the tables `installation_secret_keys` and `agent_hmac_key`. They must come from the same installation. |
| `the server cannot confirm the maintenance state` | The database and its log. |
| `the server cannot make and store a key` | The database, the audit log and the key wrapper. |

When the stored key is damaged or its installation key is lost, take both from a
backup.
The server must run for a restore. Use one of these ways:

- The server is in maintenance mode. It starts with the bad key, so restore a
  backup.
- The server is not in maintenance mode. It does not start on this database.
  Start it on an empty database with the same key-encryption key, then restore a
  backup, as for a recovery on a new machine. Keep the old database until the
  restore ends.

The caller of the restore must hold `server:restore-access`, or be the bootstrap
administrator. A restore by another caller keeps the bad key of the database,
unless the setting
[`restore.replace-access-tables`](restore-access-setting.md) is `true`.

A restore keeps or replaces the key together with the installation key that
seals it. The secret items always come from the backup, with their installation key. See
[Back up, restore and upgrade](backup-restore-upgrade.md).

## Errors

| Status | Code | Cause and command |
| --- | --- | --- |
| 400 | `agent-connection.secret-invalid` | The name, the value or the reference is not valid. Send a name of 1 to 128 bytes, a value that is not empty, and a reference of the form `itm-...` from the item list. |
| 400 | `agent-connection.allowlist-invalid` | A host or a CIDR rule is not valid, or a rule starts in an address that no range opens. Send host names and ranges such as `10.0.0.0/8`. |
| 404 | `agent-connection.secret-not-found` | No item has this reference. List the items with `GET /api/agent/secrets`. |
| 404 | `agent-connection.not-connected` | The server holds no connection document. No route writes a connection document yet. |
| 409 | `agent-connection.secret-in-use` | A stored document refers to the item. Disconnect with `DELETE /api/agent/connection`, then delete it. |
