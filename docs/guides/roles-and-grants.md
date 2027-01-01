# Roles and grants

This guide shows how to read the built-in roles, make a custom role, give a
role to a principal or a group, and take a grant away.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A role is a named set of actions. A grant gives a role to a holder on an
object. The holder is a principal or a group. The object is the installation,
a namespace, a collection, a unit, a profile, a profile folder or a service
principal. Every permission is a
grant, so a person can list, audit and revoke each one. A role does not
give a right by itself.

The examples use a token in `$TOKEN` and the host `dustpan.example.com`. See
[Principals and groups](principals-and-groups.md) for the holders, and
[Access review](access-review.md) for the export of the grants.

## Read the roles

`GET /api/server/roles` lists the built-in roles and then the custom roles,
the custom roles ordered by name. Every signed-in principal can read the list.
The answer is not paged.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  https://dustpan.example.com/api/server/roles
```

`GET /api/server/roles/{id}` returns one role. An unknown role gets `404`.

A role has an `id`, a `name`, a `description`, the list of `actions`, and a flag
that says whether the role is built in.

## Built-in roles

The server defines these roles. Their actions are fixed in the code. The
server does not store them, and an operator cannot change them.

| Role | What it holds |
| --- | --- |
| `viewer` | Read the namespace, the collections, the units, the outputs (the action `unit:read-outputs`), the profiles and the gates. Read the runner pools, the runners and the source filter (`namespace:read-runners`). Read jobs (`job:read`). Read blueprints (`blueprint:read`). Read change orders (`changeorder:read`). Manage its own saved views. |
| `auditor` | Everything in `viewer`, plus the audit log and the access of each object. |
| `secret-viewer` | Everything in `viewer`, plus read the secrets of a unit. |
| `planner` | Everything in `viewer`, plus start jobs that only plan (`unit:run-plan`), and read their masked plans (`job:read-plans`) and their logs (`job:read-logs`). Create and close change orders (`changeorder:author`). |
| `writer` | Everything in `planner`, plus write, encrypt and decrypt state, read secrets and set the context of a unit. |
| `maintainer` | Everything in `writer`, plus manage, move, restore and lock units. It cannot delete a unit that still has resources (`unit:delete-forced`). It also manages collections and their units. It reads and uses the git host connections and the placement rules. It manages runner pools and runners (`namespace:manage-runners`), and defines custom steps (`unit:define-steps`). |
| `admin` | Every action of the data family, except `namespace:break-gate-error`. This includes the management of access on the namespace, and the start of jobs that apply, destroy or write back (`unit:run-apply`, `unit:run-destroy`, `unit:write-back`). It also includes the publish and the retire of blueprints (`blueprint:publish`, `blueprint:retire`). |
| `installation-operator` | Every action of the operator family for the installation, except `namespace:break-freeze` and `installation:break-gate-error`. This includes the change of the audit checkpoints (`server:manage-audit`), and the model connection and its keys (`server:manage-agent`). |
| `freeze-breaker` | The action `namespace:break-freeze`, granted on the installation. It lets the holder start a job through an active freeze with a `breakFreezeReason`. It holds no other action. Grant it with `POST /api/server/grants` and the body `{"subject":"principal:<id>","role":"freeze-breaker"}`. See the [freeze guide](freeze.md). |
| `gate-breaker` | The action `namespace:break-gate-error`, granted on a namespace. It lets the holder ask for a break-glass pass for the gates in error of a change. It holds no other action. |
| `installation-gate-breaker` | The action `installation:break-gate-error`, granted on the installation. With `gate-breaker`, the pass also covers a final gate of the installation in error. It holds no other action. |
| `account-administrator` | The administration family, except the sign-in management, the access restore and `installation:grant-gate-breaker`, plus the data family and the delegation family. It makes the tokens of each service principal whose reach is inside its own reach. |
| `site-administrator` | The operator, administration, data and delegation families. It holds each action of these families, except the actions of the caller's own access and the housekeeping actions. It also does not hold the two break-glass actions for a gate in error, but it can give them and take them away (`installation:grant-gate-breaker`). No built-in role holds an action that no family lists. `runner:join` and `runner:claim` are in no family on purpose: only a join token, a runner key or a job session holds them. |
| `token-manager` | The action `principal:manage-tokens`, which issues service tokens. |

The `planner` role cannot apply, destroy, approve, cancel or read secrets. The [planner role guide](planner-role.md) describes the role in detail.

The server has no role named `namespace-admin`. `GET /api/server/roles/namespace-admin`
and a grant create with this role answer `404`. Use the role `admin`.

A person can give only the actions that the person holds. The two break-glass
actions of a gate in error are the one exception. A holder of
`installation:grant-gate-breaker` gives them and takes them away without
holding them. See
[Pass a gate in error with a break-glass](gate-break-glass.md#give-a-person-the-action).

The audit entry of a grant that a person makes to themself has the change
`selfGrant` with the value `true`. The same is true for a grant to a group that
has the person as a member, and for an update of a custom role that gives an
action to its author. The entry of a role update names the actions in the changes
`actionsAdded` and `actionsRemoved`. The [access review](access-review.md) shows
`selfGranted` for the row.

## Make a custom role

`POST /api/server/roles` makes a custom role. The caller needs
`server:manage-roles`, with a fresh sign-in. The answer is `201`.

| Field | Required | Rule |
| --- | --- | --- |
| `name` | yes | 1 to 64 characters. Letters, digits, `-`, `_` and `.` are allowed. The name cannot start with `.` or `-`. |
| `actions` | yes | At least one action. Each action must be in the action catalog. A caller cannot use the self actions. |
| `description` | no | At most 1000 bytes. |

A change that needs a fresh sign-in is made in the console. The console sends the session cookie `__Host-dustpan_session` and the `X-Dustpan-CSRF` header. A stored access token gets `403` with `mfa.fresh-step-required`. The body of the create is:

```json
{"name":"deployer","description":"Plans and reads the units","actions":["unit:run-plan","unit:read","unit:write"]}
```


These rules apply to the actions of a custom role:

- **The caller must hold every action.** A role can give no action that the
  caller does not hold on the installation. Otherwise the answer is `403`.
- **A name equal to a built-in name is refused with `400`.** The check does not
  depend on case.
- **A name that a custom role already uses is refused with `409`.** The check
  does not depend on case.

## Change a custom role

`PATCH /api/server/roles/{id}` changes `name`, `description` or `actions`. The
body must hold at least one of them. The caller needs `server:manage-roles`,
with a fresh sign-in.

- A built-in role cannot change. The answer is `409`.
- The caller must hold each action that the new list adds, and each action
  that the change takes away. Otherwise the answer is `403`.
- A role that a grant holds on an object other than the installation can keep
  only the data actions. Otherwise the answer is `409` with the message
  `role in use`.

A built-in role can get a new action in a new version of the server. A custom
role does not change. The holder of a custom role gives and takes away a
built-in role only while their grants together hold each action of it. So after an
upgrade, a grant or a revoke of `viewer` can answer `403`. The answer names the
first missing action, and the audit entry names all of them. Add
each missing action to the custom role, for example `blueprint:read`.

## Delete a custom role

`DELETE /api/server/roles/{id}` answers `204`. The row stays for the history
of the access review.

- A built-in role cannot be deleted. The answer is `409`.
- A role that a current grant holds cannot be deleted. End the grants first.
  The answer is `409` with the message `role in use`.

## Give a role with a grant

A grant has a holder, a role, an object, a creator and a time. Each grant
lasts until it is revoked, or until its expiry if it has one. See
[Give a grant an expiry](#give-a-grant-an-expiry).

The holder is written as a subject:

| Holder | Form |
| --- | --- |
| A principal | `principal:<id>` |
| The members of a group | `group:<id>#member` |

The object is set by the route. The body does not name it.

| Object | List and create | Action | Revoke by path |
| --- | --- | --- | --- |
| The installation | `/api/server/grants` | `server:manage-access` | `DELETE /api/server/grants/{id}` |
| A namespace | `/api/server/namespaces/{namespace}/grants` | `namespace:manage-access` | `DELETE /api/server/namespaces/{namespace}/grants/{id}` |
| A collection | `/api/server/namespaces/{namespace}/collections/{collection}/grants` | `collection:manage-access` | `DELETE .../collections/{collection}/grants/{id}` |
| A unit | `/api/server/namespaces/{namespace}/unit-grants?tool=<tool>&unit=<name>` | `unit:manage-access` | `DELETE /api/server/namespaces/{namespace}/unit-grants/{id}?tool=<tool>&unit=<name>` |
| A profile | `/api/server/namespaces/{namespace}/profiles/{profileID}/grants` | `namespace:manage-access` on the profile | `DELETE .../profiles/{profileID}/grants/{id}` |
| A profile folder | `/api/server/namespaces/{namespace}/profile-folders/{folder}/grants` | `namespace:manage-access` on the folder | `DELETE .../profile-folders/{folder}/grants/{id}` |
| A service principal | `/api/server/principals/{principal}/grants` | `server:manage-access` on the principal | `DELETE /api/server/principals/{principal}/grants/{id}` |

The unit routes need both `tool` and `unit`, also the revoke route. Without
them the answer is `400`. The profile routes name the profile by its `prf-` ID
only: a name answers `400`. Read the ID with
`GET /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}`. A profile that
does not exist or is deleted answers `404`. A folder is the first segment of a
profile name with two segments, for example `payments` of `payments/aws-prod`.
A folder that is not a folder name answers `400`. The route of a service principal lists and makes the
grants whose object is the principal, that is, who can act as it. It does not
list the grants that the principal holds.

Create a grant. The body holds `subject` and `role`.

A stored access token gets `403` with `mfa.fresh-step-required`. The body of the grant is:

```json
{"subject":"group:grp-...#member","role":"viewer"}
```


A grant answers `201` with the grant. The grant has these fields: `id` (with
the prefix `grt-`), `subject`, `role`, `object`, `createdAt` and `createdBy`.
The `object` is `@server`, a namespace name, `<namespace>/<collection>`, a
unit reference, `profile/<namespace>/<prf-ID>` or
`profile-folder/<namespace>/<folder>`.

Some rules apply to a create:

- The role must exist, or the answer is `404`.
- A role with operator or administration actions goes on the installation only.
- A grant on a service principal names a service principal, and it takes only
  delegation roles.
- A grant of a delegation role, such as `token-manager`, on a service principal
  needs a caller that holds the reach of that principal. Otherwise the answer is
  `403`. Each disabled service principal counts as if it were enabled, also one that
  the principal acts as through others. The refusal names the disabled
  principals that you can read. A disabled principal gives the caller nothing.
  See [Access tokens](access-tokens.md) for the reach.
- The caller must hold every action of the role on that object. Otherwise the
  answer is `403`.
- A current grant with the same subject, role and object gets `409`.
- A grant that makes a group protected can need a decision on the trust of the
  group. See [Give a sensitive role to a group](#give-a-sensitive-role-to-a-group).

A create on the installation, on a namespace, on a collection or on a service
principal needs a fresh sign-in. A stored access token gets `403` for these creates.
A create on a unit, on a profile or on a profile folder does not need a fresh
sign-in.

## Give a sensitive role to a group

A group is protected when it holds a sensitive action on the installation. A
data role there protects the group too, for example `writer`. The roles `viewer`
and `auditor` do not. See
[Groups](principals-and-groups.md#groups) for the exact rule. A grant on the
installation or on a service principal can make a group protected. The identity
provider can then hand out the new rights, so the server asks you to decide the
trust of the group in the same request.

The server asks for the decision when the group is protected after the grant and
one of these two cases applies:

- The group was not protected before, and it has a member that an identity
  provider manages. A suspended member counts too.
- The group is already trusted from the identity provider. A person made that
  decision for the old rights of the group.

Without the decision the answer is `400` with `access.trust-decision-required`.
The server stores nothing. Put the decision in `trustIdentityProvider`:

```json
{"subject":"group:grp-...#member","role":"installation-operator","trustIdentityProvider":false}
```

| Value | Effect |
| --- | --- |
| `true` | The identity provider can add members to the group. |
| `false` | The group is not trusted. The identity provider cannot add members while the group is protected, unless the setting for full sync is on. |

The current members of the group stay with both values, and they get the new role.
Read the members with `GET /api/server/groups/{id}/members` before you decide.

`true`, and `false` for a group that is trusted now, change the trust. They need
`server:manage-sign-in` and a reach that covers the group with the new grant. See
[Trust the identity provider for a group](group-trust-identity-provider.md).
Each decision needs a fresh sign-in when the setting `freshAuthEnabled` is on.
The server writes the grant and the decision together, with one audit entry for
each.

A decision on a grant to a principal, or on a grant inside a namespace, answers
`400`.

The server asks only when you make a grant to the group on the installation or on
a principal of the installation. A change of a custom role, a
grant to a service principal that the group can act as, and a grant to the group
in a namespace can also give a group more rights. Read `protected` and `identityProviderTrust` of the group after such
a change.

## Give a grant an expiry

A grant can end by itself. Add the optional field `expiresAt` to the body of
the create. The value is a time in RFC 3339 format:

```json
{"subject":"principal:prn-...","role":"auditor","expiresAt":"2027-01-15T09:00:00Z"}
```

Use two digits for the hour and a period before fractional seconds, with 1 to
9 digits. A numeric
offset has hours from 00 to 23 and minutes from 00 to 59. For example,
`2027-01-15T10:00:00.500+01:00` is `2027-01-15T09:00:00.500Z`.

The time must be later than the server time, and at most 366 days after it.
Any other value, for example a past time, an empty string or a number, gets
`400`. A grant with no `expiresAt` has no expiry. The answer of the create and
the grant list show `expiresAt` for a grant that has one.

- At its expiry time, a grant gives no access. The server checks the time on
  each request, so the end does not wait for the sweep. A grant that has its
  exact expiry time gives no access. The call of the holder gets `403` with the
  code `access.denied`.
- The server checks for expired grants each minute and ends up to 500 per run.
  For each grant it ends, the server sets the end time to the expiry time and
  writes a separate audit entry with the grant ID, subject, role and object.
  The grant stays in the records, and the access review shows it.
- Until the sweep ends it, an expired grant stays in the grant list. Read its
  `expiresAt` to see that it gives no access.
- A revoke before the expiry keeps its own end time. The sweep does not change
  it.

To see when a grant ended, read the [access review](access-review.md). The
field `effectiveUntilMs` of the row of an expired grant is its expiry time.

## List and revoke grants

The list uses the same action as the create. A caller who can only read gets
`403`. The list takes `holder` and `role` filters. A `holder` takes the subject
form above. The list is paged, with `limit` and `cursor`. Each grant in the
list also shows `holderName` and `holderKind`.

Revoke a grant by its path, or by its ID alone with `DELETE /api/server/grants/{id}`.
The ID route needs the manage action of the grant's object, and the caller
must also hold the read action of that object. A caller without the read
action gets `404`, not `403`. A revoke answers `204`. The grant is ended, and
the history keeps it.

A revoke takes effect on the next request. The server reads the stored grant
for each request and keeps no allow, so a personal access token whose only
grant ended gets `403` on the next CLI command. To see which grants a token
still holds, read an [access review](access-review.md) of an object with the
`subject` filter, for example
`GET /api/dustpan/v1/namespaces/{namespace}/access-review?subject=principal:<id>`.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X DELETE -H @- \
  https://dustpan.example.com/api/server/grants/grt-...
```

The revoke of the last site administrator is refused with `409` and the code
`access.last-site-administrator`. The refusal writes an audit entry with the
outcome `failure` and the reason `access.last-site-administrator`. The rule
counts only an administrator that can sign in and whose role has no end. See
[Site administrators](../reference/code-rules.md#site-administrators).

A revoked housekeeping grant (`housekeeping:<purpose>`) stays revoked. The
server writes these grants only at the install and when it creates a
namespace, and never writes them again. To find the grants, read the access
review with the `subject` filter of the principal, then revoke each grant by
its ID:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "https://dustpan.example.com/api/dustpan/v1/access-review?subject=principal:<id>"
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X DELETE -H @- \
  https://dustpan.example.com/api/server/grants/grt-...
```

A grant on one collection reaches only that collection and its units. A writer
on collection A that writes a unit of collection B gets `403` and nothing
changes. A viewer reads the state with `pulumi stack export` or
`tofu state pull`, but a write such as `pulumi up` or `tofu apply` gets `403`
and nothing changes. When a command is refused, read the access review of the
collection to find the missing grant:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "https://dustpan.example.com/api/dustpan/v1/namespaces/acme/collections/payments/access-review?limit=100"
```

A token with a grant on a collection or on a unit in a namespace also
discovers that namespace, which the OpenTofu CLI and the Pulumi CLI read
first. The answer names the namespace and its entitlements, and a list shows
only the items that the caller may read. Any other caller gets the same `404`
as for an unknown namespace, with the same body. A revoked grant loses
discovery on the next request. An answer that a grant allowed carries the
response header `X-Dustpan-Grant-Id`, with the stable ID of the grant, never
a name. An answer that no grant allowed, for example an administrator's,
carries no such header.

A job token discovers only the namespace of its job, and only through the
start-up reads of its tool: the entitlement set, `GET /api/user` and
`GET /api/user/organizations/default`. The answer names the grant of the person who started the job,
also when it is a grant on the namespace or on the installation. See [Jobs and agents](../reference/code-rules.md#jobs-and-agents).

## Grants on the installation and namespaces

The setting `access.installationGrantsReachNamespaces` decides if a grant on
the installation (`@server`) gives its role actions inside a namespace. The
default is `true`. With `true`, the role of a grant on `@server` works in every
namespace.

With `false`:

- A grant on `@server` gives only the actions of the operator scope, for
  example `server:read-settings`. It gives no action inside a namespace, and
  no action on a collection, a unit or a service principal of a namespace.
- A grant on a namespace gives the actions of its role on that namespace only.
  The setting does not change this grant.
- Support access is a grant on the namespace. It is not a grant on `@server`,
  so the setting does not limit it.
- The bootstrap administrator token is not a grant. The setting does not limit
  it.

A request that needs an action inside a namespace, and that holds only a grant
on `@server`, gets `403`. The body names the action and the kind of the object, not the namespace. To find
the grant on `@server`, read the access review of the installation:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  https://dustpan.example.com/api/dustpan/v1/access-review
```

To read the value and its source, use `GET /api/dustpan/v1/settings`. To restore
the effect of the grant on `@server`, set the value back to `true` with
`PATCH /api/dustpan/v1/settings`. A change from `false` to `true` needs a fresh
sign-in. A stored access token gets `403` with `mfa.fresh-step-required`, so
make the change in the console.

## Ask why an action is allowed or denied

`GET /api/dustpan/v1/me/access?object=...` answers for the caller. It lists the
grants that give the caller an action on one object, and the roles that would
give a missing action. `GET /api/dustpan/v1/me/access/objects` pages the same
answer by type. Give `type` as `namespace`, `collection`, `unit` or `principal`,
with an optional `action`.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "https://dustpan.example.com/api/dustpan/v1/me/access/objects?type=namespace&action=unit:write"
```

The answer holds `objects`, the objects of the page, and `total`. When a grant
on the installation, or the administrator flag, covers every object, the
answer has `"all": true` and no objects. `excluded.namespaces` then names the
namespaces whose objects `all` does not cover, in name order. A namespace is in
it when its IP allowlist does not contain the client address (see
[IP allowlists](ip-allowlists.md#what-a-list-shows)). The list does not name a
namespace whose read an access limit forbids you, so `all` can cover less than the
answer shows. The list is empty when `all` is `false`, and for the type `principal`.

```json
{"type": "namespace", "action": "unit:write", "all": true,
 "excluded": {"namespaces": ["acme"]}, "objects": [], "total": 0, "nextPageToken": ""}
```

Any signed-in principal can read its own access. The caller only sees its own
grants here. For the grants of other principals, use the access review in
[Access review](access-review.md).

## Errors

Most role and grant refusals carry a message and no `errorCode`. Read the status
code and the message. A grant that needs a decision on the trust of a group
answers `400` with the `errorCode` `access.trust-decision-required`.

| Status | Case |
| --- | --- |
| `400` | A role, a grant, a filter or a cursor is not valid. |
| `403` | The caller lacks an action that the role or the grant needs. |
| `404` | The role or the grant does not exist. |
| `409` | A name is taken, the role is built in or in use, or the grant already exists. |

Principal refusals, such as `principal.no-working-break-glass` and
`access.last-site-administrator`, carry an `errorCode`.
