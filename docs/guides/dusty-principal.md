# Read the Dusty principal

This guide shows how to read the agent principal that the model connect
request makes: the record of Dusty, its sponsors and its ceiling grants.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A model connection makes Dusty as an agent principal. The connecting
administrator is its creator and its first sponsor. Dusty holds the built-in
role `agent-tools-read` on the installation and the built-in role `agent-tools`
on the namespaces that the administrator picked. The connect refuses a
namespace when the administrator does not hold `namespace:manage-access` on
it. The refusal stores no record and no grant, and it writes a denied audit
entry. The record has the kind
`agent` and the subject `dusty`. The server makes the record, and no route
makes one. No HTTP route makes the connect yet, so this guide reads a record
that the server made. See [Principals and groups](principals-and-groups.md) for the other
kinds of principal.

The examples use `$TOKEN` for an access token and `$OPENDUSTPAN_URL` for the
address of the server. The caller needs the action `server:read-principals`
for the record, `server:manage-access` for the grants of the installation and
`namespace:manage-access` for the grants of a namespace.

## List the agent record

`GET /api/server/principals?kind=agent` lists the principals of the kind
`agent`. The list takes the query values of the principal list: `limit` and
`cursor`.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "$OPENDUSTPAN_URL/api/server/principals?kind=agent"
```

A page holds `principals`, `nextCursor` and `total`. Each principal of the kind
`agent` adds these fields:

| Field | Meaning |
| --- | --- |
| `sponsors` | The stable IDs of the persons that answer for the agent. Dusty has 1 to 5 sponsors. |
| `creator` | The stable ID of the person that made the record. |
| `ceilingGrants` | The stored grants of the agent that you may read, with `id`, `subject`, `role`, `object`, `createdAt` and `createdBy`. |

The `object` of a grant is `@server` for the installation, and the name of the
namespace for a grant on a namespace. The role `agent-tools-read` holds the
viewer actions on the installation, so Dusty reads every namespace. The role
`agent-tools` holds the plan action of a unit and the read actions of its jobs.
The roles are defined in the binary. Each grant is a stored row, and a person
can list it and revoke it. See [Roles and grants](roles-and-grants.md) for the
actions of each role.

## Read the sponsors

The `sponsors` field holds the stable IDs of the sponsors, and the `creator`
field holds the stable ID of the creator. At the connect, each sponsor is a
person that is not disabled. The platform does not yet refuse to disable a
sponsor. To read the subject of a sponsor, read the principal:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "$OPENDUSTPAN_URL/api/server/principals?kind=person"
```

The answer holds the `subject`, the `displayName` and the `kind` of each
person. Match the `id` of a person with the `sponsors` field of the record of
Dusty.

## Read the grants

The `ceilingGrants` field holds the grants of Dusty that you may read. A grant
on the installation needs `server:read-access` on the installation. A grant on
a namespace needs `namespace:read-access` on that namespace. Without the
action, the record has no row for that grant. To read the grants of the
installation, use the grant list:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "$OPENDUSTPAN_URL/api/server/grants"
```

To read the grants of one namespace, name the namespace:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "$OPENDUSTPAN_URL/api/server/namespaces/acme/grants"
```
