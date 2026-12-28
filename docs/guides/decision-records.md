# Read a decision record

This guide tells you how to read one decision record that the server stored. A
decision record shows why a gate or an access limit allowed or refused an
action. See [Gates and access limits on state writes](state-write-gates.md).

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

## Find the record ID

When a gate refuses a state write, the refusal text names the record ID and the
read route. The ID starts with `gdr-`. An approval at a CLI cannot wait, so the
server refuses the write and names the record ID in the same way.

## Read a record of a namespace

Set `SERVER` to the base URL of the server, `TOKEN` to an access token and
`RECORD` to the record ID. Then send:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/decision-records/$RECORD"
```

The answer is the stored record as JSON. It holds the record ID, the decision
point, the outcome and the gates that the server evaluated. The record of a
change decision point also holds the keys of the secret inputs of the change
(`secretKeys`). A record never holds a secret value.

When an access limit refuses a call on an object that is not a stack or a
workspace, for example a namespace, the record has no unit. Its field `access`
then holds the object, the SHA-256 of the facts and the result of each access
limit. Refusals of the same principal and the same action by the same limits
within 60 seconds share one record, and `object` names the first of them. The
record of a call on a namespace that does not exist is a record of the
installation.

A record can say that no gate decided. The result is then `error`, and each unit
has a `cause`, no gate and no `facts`. The change was refused. The cause is one
of these texts:

| Cause | What to do |
| --- | --- |
| `The server could not read the unit.` | Start the change again. If it fails again, read the server log. |
| `The server does not know the unit.` | Check that the stack or workspace exists. |
| `The server could not read the gates of the change.` | Start the change again. If it fails again, read the server log. |
| `The path sets of the unit are not valid together.` | Two scopes of the unit have a path set with the same ID. Give one of them another ID. |
| `This server cannot make the facts of the change.` | This version of the server cannot check such a change. |
| `The server could not make the facts of the change.` | Read the server log. |
| `The facts of the unit are above the size limit.` | The facts of this one unit are too large, also after the server emptied each list that it can empty. Shorten what stays, for example the labels of the unit or the names of its external checks. |
| `The server could not prepare the check of the gates.` | Read the server log. |
| `The check of another unit of the change failed.` | Read the cause of the other unit in the same record. |

The `cause` is empty for a unit that the gates decided on.

The caller needs these actions on the namespace:

- `namespace:read`
- `namespace:read-gates`

## Read a record of an installation object

A record of an access limit on an installation object has its own route:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- \
  "$SERVER/api/dustpan/v1/decision-records/$RECORD"
```

The caller needs the action `installation:read-gates` on the installation. The
installation operator and site administrator roles hold it.

The server writes such a record when an access limit refuses an action on the
installation, on a principal, or on a namespace that does not exist.

## Errors

- 404 with the code `gate.not-found`: the server has no record with this ID that
  you can read. The answer is the same for an ID that is not valid, a record of
  another namespace, a record that does not exist, a caller with no credential
  and a caller without the read action. The body never tells you that a record
  exists. The server writes an audit entry for each read that the access check
  refuses. It writes no entry for an ID that is not valid or a record that does
  not exist.
- 503 with the code `gate.unavailable`: the decision record store cannot answer.
  Check the health of the server with `opendustpan health --listen <address>`, then send the
  request again.
