# Principals and groups

This guide shows how to create, read, change, disable and delete principals,
and how to make groups and manage their members.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A principal is a party that can hold a grant. A principal is a person, a
service or a workload. A group holds principals. A grant that names a group
gives each member of the group the rights of the grant. See
[Roles and grants](roles-and-grants.md) for the grants.

The examples use a token in `$TOKEN` and the host `dustpan.example.com`. The
caller needs the action that each step names. Each route needs a sign-in, see
[Access tokens](access-tokens.md) for how to make a token.

A change that needs a fresh sign-in is made in the console. The console sends the session cookie `__Host-dustpan_session` and the `X-Dustpan-CSRF` header. A stored access token gets `403` with `mfa.fresh-step-required`. The group changes below need a fresh sign-in, and each one names the console path.

## Principal kinds

| Kind | What it is |
| --- | --- |
| `person` | A person who signs in to the console or the CLI. Only a person can be a break-glass account. |
| `service` | A machine that uses a service token. |
| `workload` | A machine that proves its identity with a JWT or a client certificate. |
| `agent` | An agent that acts for a person. A person cannot create it through this API. `GET /api/server/principals` filters by it. |

An account of an identity provider can become a service principal at a sign-in, when
a service classification rule matches its username. Such an account
[gets no access token](access-tokens.md#no-token-for-an-external-service-principal)
and no console session. The server tells the person only that the sign-in is
refused. The denied audit entry has the cause and the rule.

A create request for a person, a service or a workload with the subject `dusty`
answers `400` with the code `agent.subject-reserved`. The subject belongs to the
agent principal. The model connect service refuses a sponsor list with the
code `agent.sponsor-invalid` when a sponsor is not a person or is disabled, or
when the list does not hold 1 to 5 sponsors. No HTTP route makes the connect
yet.

## Create a principal

`POST /api/server/principals` creates an installation principal. The caller
needs `server:manage-principals` on the installation. The answer is `201` with
the new principal.

| Field | Required | Rule |
| --- | --- | --- |
| `subject` | yes | 1 to 255 characters. The first character is a letter or a digit. The other characters are letters, digits, `.`, `_`, `@`, `+`, `:`, `/` or `-`. The subject is case-sensitive. |
| `kind` | yes | `person`, `service` or `workload`. |
| `displayName` | no | At most 255 bytes. Without a value, the subject is the name that people see. |

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Content-Type: application/json" \
  -d '{"subject":"alex@example.com","kind":"person","displayName":"Alex"}' \
  https://dustpan.example.com/api/server/principals
```

The server refuses some subjects, and it answers `400` with the code
`principal.reserved-subject`:

- a subject that starts with `dev:`,
- a subject that starts with `system:namespace-service:`,
- a subject that starts with `namespace-principal:`, in any letter case,
- the bootstrap administrator subject `admin`, and a subject that starts with
  `admin` followed by a character that is not a letter.

A subject that another principal already uses gets `409` with the code
`principal.already-exists`.

The subject cannot change after the create. To change the name that people
see, change `displayName`.

### Create a namespace principal

A namespace principal belongs to one namespace. It is always a `service`
principal.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Content-Type: application/json" \
  -d '{"subject":"deploy-bot","displayName":"Deploy bot"}' \
  https://dustpan.example.com/api/server/namespaces/acme/principals
```

In this request, `subject` is the short name of the principal: 1 to 128
characters. The first character is a letter or a digit. The other characters are
letters, digits, `.`, `_`, `@`, `+` or `-`. Without a `displayName`, the short
name is the name that people see.

The answer holds the short name in `name`. The server makes the `subject` from
the ID:

```json
{
  "id": "prn-4sc2fzaafdx7rwmffhyg",
  "subject": "namespace-principal:prn-4sc2fzaafdx7rwmffhyg",
  "name": "deploy-bot",
  "namespace": "acme",
  "kind": "service"
}
```

A short name is unique in its namespace only. Another namespace can have a
principal with the same name, and the create does not tell you about it. A name
that a principal of the same namespace already uses gets `409` with the code
`principal.already-exists`. To find that principal, send the list request with
`prefix` and the name.

A lock, an approval and an audit entry keep the `subject`, which holds the ID. So
they never apply to another principal with the same name. This includes a
principal that you delete and make again: give the new one its own grants. To name
the principal in the `users` of an approval rule, use its `subject`.

The caller needs `namespace:manage-principals` on the namespace. The other
namespace routes for these principals are the list, the read, the change and
the delete, with the same path under `/api/server/namespaces/{namespace}/principals`.
The read routes need `namespace:read-access`. The list is in the order of the
names, and its `prefix` matches the start of the name. A principal of another namespace
gets `404` on these paths.

## Read principals

`GET /api/server/principals` lists the installation principals. The caller
needs `server:read-principals`. The list takes these query values:

| Query | Meaning |
| --- | --- |
| `limit` | Page size, from 1 to 1000. The default is 100. |
| `cursor` | The `nextCursor` of the page before. |
| `prefix` | Only the principals whose subject starts with this text. |
| `kind` | Only the principals of this kind. An unknown kind gets `400`. |
| `source` | Only the principals of this source, for example `builtin`. An unknown source gets `400`. |

A page holds `principals`, `nextCursor` and `total`. An empty `nextCursor` marks
the last page. A `limit` that is not a number, or is less than 1, gets `400`
with the code `request.page-size-invalid`. A `limit` above 1000 gets `400` with
the code `principal.invalid`.

`GET /api/server/principals/{id}` returns one principal. An unknown principal
gets `404` with the code `principal.not-found`.

A principal has these fields:

| Field | Meaning |
| --- | --- |
| `id` | The ID, with the prefix `prn-`. |
| `subject` | The subject. For a service principal of a namespace, it is `namespace-principal:` and the ID. |
| `name` | The short name of a service principal of a namespace. Empty for each other principal. |
| `displayName` | The name that people see. |
| `kind` | `person`, `service` or `workload`. |
| `source` | Where the principal came from, for example `local`. The server makes the housekeeping principals with the source `builtin`. |
| `createdAt`, `updatedAt` | The times, as RFC 3339 strings in UTC. |
| `disabledAt` | The time of the disable, or `null` when the principal is enabled. |
| `namespace` | The namespace of a namespace principal. Empty for an installation principal. |
| `groupCount` | The number of groups the principal is in. |
| `temporaryAdministrator` | Whether the principal is a temporary administrator. `true` with a `null` `temporaryExpiresAt` means that the server could not read the temporary administrator records after a change, and marked the person to be safe. |
| `temporaryExpiresAt` | The end of the temporary administrator period. `null` when the principal has no period, or when the server could not read it. |

### Find the housekeeping principals

The explanation page [Housekeeping principals](../explanation/housekeeping-principals.md)
lists each housekeeping principal, its roles and when it runs.

The server has one housekeeping principal for each automatic task, for example
the sweep of expired tokens. Each one has the kind `service` and the source
`builtin`. To list them, send
`GET /api/server/principals?kind=service&source=builtin`. To see what one of
them may do, send `GET /api/dustpan/v1/access-review?subject=principal:<id>` with
the `id` of the principal. Each row has a role, an object, the creator and a
time. A created namespace gives a grant to each of the nine housekeeping
principals that act inside a namespace. A role on the installation holds no
action inside a namespace. So `housekeeping:agent-reaper` holds two roles:
`housekeeping-agent-reveal-sweep` on the installation and
`housekeeping-agent-run-reaper` on each namespace. The access review of the namespace,
`GET /api/dustpan/v1/namespaces/{namespace}/access-review?subject=principal:<id>`,
lists it. The route `GET /api/server/principals/{principal}/grants` lists the
grants on the principal as an object, not the grants that it holds.

A housekeeping principal acts only in the server. The server refuses an access
token, a session and a trust rule for one. A request for a token of a
housekeeping principal gets `403` with the code `principal.housekeeping`. A
grant to a housekeeping principal of a role that its purpose does not hold gets
`422` with the code `access.grant-out-of-purpose` and the name of the purpose.
Only the roles in this guide are roles of a purpose. To see them, send
`GET /api/dustpan/v1/access-review?subject=principal:<id>`.

The server creates 18 housekeeping principals at install time. It gives each
of the following ten principals one grant on `@server`:

- `housekeeping:agent-reaper`
- `housekeeping:artifact-sweep`
- `housekeeping:blob-sweep`
- `housekeeping:checkpoint-sweep`
- `housekeeping:grant-expiry`
- `housekeeping:name-lock-prune`
- `housekeeping:source-sweep`
- `housekeeping:registry-sweep`
- `housekeeping:temp-admin-expiry`
- `housekeeping:token-sweep`

`housekeeping:profile-purge` holds the role `housekeeping-profile-purge` in
each namespace. It purges each deleted profile whose recovery window ended,
with the action `profile:purge`. A revoke of its grant on a namespace stops
the purge of the profiles of that namespace, and each run then writes an
audit entry with the outcome `denied`.

`housekeeping:changeorder-expiry` holds the role
`housekeeping-changeorder-expiry` in each namespace, with only the action
`changeorder:expire`. Its hourly reconcile ends nonterminal change orders whose
30-day idle timeout passed, except `applying` orders. When you revoke the grant,
the first refused check leaves that order and the later orders of the namespace
unchanged for the rest of the run and writes one audit entry with the outcome
`denied`. Other namespaces continue, and orders that expired before a mid-run
revoke stay expired.

`housekeeping:item-key-cleanup` holds the role `housekeeping-item-key-cleanup`
in each namespace, with the action `namespace:clean-up-item-keys`. It deletes the
[item key blobs that no record names](s3-blobs.md#item-key-blobs-and-clocks).
When you revoke its grant on a namespace, or when the namespace has an active IP
allowlist, these blobs stay. Each run then writes an audit entry with the outcome
`denied` that names the cause.

`housekeeping:write-back-cleanup` holds the role
`housekeeping-write-back-cleanup` in each namespace, with the action
`job:clean-up`. When a write-back job ends without success, it closes the review
request of the job and deletes its branch. When you revoke its grant, the review
request and the branch stay. The job then says so in the field `cleanup`.

`housekeeping:history-retention` redacts the stored plans and the job logs whose
retention period ended. It holds the role `housekeeping-history-retention` in each
namespace, with the action `unit:redact`. When you revoke its grant, the plans and
the logs of the namespace stay readable after their period. Each run that finds
such an item then writes an audit entry with the outcome `denied` for each stack or
workspace that refused it, at most 11 in each namespace. See
[How long plans and logs stay](jobs.md#how-long-plans-and-logs-stay).

The sweep of inactive tokens, the expiry of temporary administrators and the
rotation of issuer keys each run as their own principal:
`housekeeping:token-sweep`, `housekeeping:temp-admin-expiry` and
`housekeeping:issuer-rotation`. Each audit entry of a run has the principal as
its subject. Before a run changes a record, the server checks the stored grant
of the principal. When you revoke the grant, the next run changes nothing and
writes one audit entry with the outcome `denied`. The entry names the
principal and the action that it does not hold. The other tasks continue to
run. A temporary administrator whose period ended cannot sign in, also when
the grant of `housekeeping:temp-admin-expiry` is revoked. Without that grant,
the server also gives no warning before the last site administrator expires: the
check runs each 5 minutes and writes one `denied` entry each time. To start a task
again, grant its role to its principal again, for example the role
`housekeeping-token-sweep` on `@server`.

The access review shows the install time and the creator of each grant.
`@server` means the server itself. It appears as the creator in the access
review and as the subject of each of the nine audit entries. The server
does not write these grants again. A revoked grant stays revoked after a restart.

To read the installation audit log, send `GET /api/audit/entries` with
`organization=@server`. You need `server:read-audit` on the installation.
Look for entries with the reason `housekeeping grants of the install`.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "https://dustpan.example.com/api/audit/entries?organization=@server"
```

## Change a principal

`PATCH /api/server/principals/{id}` changes `displayName` only. The body must
hold a `displayName`. An empty body gets `400`. The caller needs
`server:manage-principals`.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X PATCH -H @- \
  -H "Content-Type: application/json" \
  -d '{"displayName":"Alex A."}' \
  https://dustpan.example.com/api/server/principals/prn-...
```

An empty `displayName` in a change sets the name back to the subject, or to the
short name of a service principal of a namespace.

## Disable and enable

A disabled principal cannot sign in and cannot use its tokens. Its grants stay
in place, but they do not work until the principal is enabled again.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  https://dustpan.example.com/api/server/principals/prn-.../disable

printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  https://dustpan.example.com/api/server/principals/prn-.../enable
```

Both routes need `server:manage-principals` and answer `200` with the principal.
Disabling works during maintenance mode.

| Case | Status | Code |
| --- | --- | --- |
| Disable a principal that is already disabled | `409` | `principal.disabled` |
| Enable a principal that is not disabled | `409` | `principal.not-disabled` |
| Disable the last enabled break-glass account | `409` | `principal.no-working-break-glass` |

An enable restores the grants of the principal. The caller must therefore hold
every action that those grants give. A caller that lacks one gets `403`.

## Delete a principal

`DELETE /api/server/principals/{id}` answers `204`. The server ends the
principal, ends its group memberships and ends its grants in one transaction.
The rows stay for the history of the access review.

The delete is refused in these cases:

| Case | Status | Code |
| --- | --- | --- |
| The last enabled break-glass account | `409` | `principal.no-working-break-glass` |
| The last site administrator | `409` | `access.last-site-administrator` |
| A subject with the prefix `system:namespace-service:` | `400` | `principal.reserved-subject` |

The server counts a site administrator for this rule only when the person can
sign in and the role has no end. A temporary administrator, a break-glass
account with no passkey and a person of a disabled sign-in provider never
count as the last one that can sign in. Give the role to a second person that
can sign in first. See [Site administrators](../reference/code-rules.md#site-administrators).

The refusal of the last site administrator writes an audit entry with the
outcome `failure` and the reason `access.last-site-administrator`.

## Groups

A group has a `name` and an optional `description`.

| Field | Rule |
| --- | --- |
| `name` | Required. 1 to 100 characters. Letters, digits, `-`, `_` and `.` are allowed. The name cannot start with `.` or `-`. Names are unique without regard to case. |
| `description` | Optional. At most 1000 bytes. |

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  -H "Content-Type: application/json" \
  -d '{"name":"payments-operators","description":"Runs the payments stacks"}' \
  https://dustpan.example.com/api/server/groups
```

The create needs `server:manage-groups` and answers `201`. A second group with
the same name, without regard to case, gets `409` with the code
`principal.already-exists`.

| Route | Action | Answer |
| --- | --- | --- |
| `GET /api/server/groups` | `server:read-principals` | `200`, a page ordered by name |
| `GET /api/server/groups/{id}` | `server:read-principals` | `200` |
| `PATCH /api/server/groups/{id}` | `server:manage-groups` | `200`. The body holds `name`, `description`, `closedToIdentityProvider`, or a combination of them. |
| `DELETE /api/server/groups/{id}` | `server:manage-groups`, with a fresh sign-in | `204` |
| `PUT /api/server/groups/{id}/trust` | `server:manage-sign-in`, with a fresh sign-in | `204`. See [Trust the identity provider for a group](group-trust-identity-provider.md). |
| `DELETE /api/server/groups/{id}/trust` | `server:manage-sign-in`, with a fresh sign-in | `204` |
| `GET /api/server/principals/{id}/groups` | `server:read-principals` | `200`, the groups of a principal |

A group has `id` (with the prefix `grp-`), `name`, `description`, `source`,
`createdAt`, `updatedAt`, `memberCount`, `closedToIdentityProvider`,
`protected`, `protectedBy` and `identityProviderTrust`.

`protected` is `true` when the group holds one of these actions on the
installation or on a principal of the installation through its own grants:

- A sensitive action. It manages the installation or its access: each operator
  action, each administration action and each delegation action, except the
  read-only server actions: each `server:read-*` action.
- A data action that the roles `viewer` and `auditor` do not hold. A data role
  on the installation can act on each namespace, so a group with `writer` there
  can write each state. The group stays protected when the setting
  `access.installationGrantsReachNamespaces` is off.

A grant inside one
namespace, and a grant that a member holds as a person, do not make the
group protected. A disabled principal of the installation counts: the group
holds a grant on a principal of the installation, and the server can enable
the principal again. A disabled service principal in `actAs` counts too, at
each place in the list. This classification is one of the
[code rules](../reference/code-rules.md) that no grant, setting or
administrator can change.

`protectedBy` names one grant that makes the group protected, so that you
can see why the group is protected:

| Field | Value |
| --- | --- |
| `grantID` | The ID of the grant. Revoke it with `DELETE /api/server/grants/{id}`. |
| `action` | The action that the grant gives. When the grant gives a sensitive action and a data action, it is the sensitive one. |
| `object` | The object of the action: `@server` for the installation, or a principal of the installation. |
| `actAs` | The IDs of the service principals that the group acts as to reach the holder of the grant, in order. It is empty when the group holds the grant itself. |
| `disabledPrincipals` | The IDs of the disabled service principals that the group acts as, on any path, and that you may read with `server:read-principals`. They give nothing now. The server can enable them again, so the flag and the check of a member add count them. |

`protectedBy` is `null` when the group is not protected. It is also `null`
when you may not read the cause: to see the cause, you need
`server:read-access` on the object of the grant, and `server:read-principals`
on each service principal in `actAs`. The `protected` flag stays the same.
When several grants
make the group protected, the server names the grant with the shortest
`actAs` list, then the lowest grant ID. Revoke that grant and read the group
again to see the next grant. After a write that the server stored, a failed
check shows the group as protected with `protectedBy: null`.

The server stores a new group before it checks whether the group is
protected. A new group holds no grant, so it is not protected.

These actions are sensitive:

| Action | Why it is sensitive |
| --- | --- |
| `installation:break-gate-error` | Gets a break-glass pass for a final gate of the installation in error. |
| `installation:grant-gate-breaker` | Gives and takes away the break-glass actions of a gate in error, without holding them. |
| `installation:manage-gates` | Saves and deletes the gates, the access limits and the approval rules that act on every namespace. |
| `installation:read-gates` | Reads the gates, the access limits, the approval rules and the decision records of every namespace. |
| `installation:store-check` | Runs the deep check of the blob store, and writes throwaway objects in it. |
| `namespace:break-freeze` | Starts a job through an active change freeze. |
| `namespace:manage-ip-allowlist` | Changes the addresses that can reach a namespace. |
| `principal:issue-enrollment-code` | Issues the code that adds the first factor of another person, and so can help an attacker who has the password of that person. |
| `principal:manage-tokens` | Makes the tokens of a service principal, and so acts as that principal with its grants. |
| `server:backup` | Starts a backup, and reads the data of the installation. |
| `server:create-namespace` | Creates a namespace, and gives its creator the admin role on it. |
| `server:delete-instance` | Deletes the version row of a server process. |
| `server:disable-audit-chain` | Turns the audit chain off. |
| `server:expire-grants` | Ends the grants that are past their end time. |
| `server:expire-temporary-administrators` | Ends the temporary administrators whose time is over. |
| `server:maintenance` | Changes the installation between normal operation and maintenance mode. |
| `server:manage-access` | Gives roles on the installation. |
| `server:manage-agent` | Stores and replaces the model keys of the installation, and disconnects the model. |
| `server:manage-audit` | Changes how the audit log protects itself, for example a new epoch of the signed audit checkpoints. |
| `server:manage-git-host` | Registers the Git host app of the installation, and maps its installations to namespaces. |
| `server:manage-groups` | Creates groups, changes their members, and so changes who holds the grants of each group. |
| `server:manage-principals` | Creates, changes and deletes principals. |
| `server:manage-roles` | Defines the actions that a custom role gives. |
| `server:manage-service-tokens` | Makes the tokens of a service principal, and so acts as that principal with its grants. No route declares it, and a stored role can hold it. |
| `server:manage-settings` | Changes the settings of the installation. |
| `server:manage-sign-in` | Changes the sign-in settings, and so who can sign in to the installation. |
| `server:manage-token-policy` | Changes the token policy, and so how long a token works. |
| `server:manage-tokens` | Revokes the personal tokens of other persons. |
| `server:observe` | Reads the metrics of the installation. |
| `server:prune-name-locks` | Deletes the expired name locks of the installation. |
| `server:restore` | Starts a restore, and replaces the data of the installation. |
| `server:restore-access` | Lets a restore replace the access tables, and so who has access. |
| `server:set-audit-chain` | Approves a change of the audit chain, on or off. |
| `server:sweep-agent-reveals` | Deletes the expired agent reveals of the installation. |
| `server:sweep-artifacts` | Deletes the expired job artifacts of the installation. |
| `server:sweep-blobs` | Deletes the expired blobs of the installation. |
| `server:sweep-checkpoints` | Deletes the superseded checkpoints of the installation. |
| `server:sweep-registry` | Deletes the registry files of the installation that no release names. |
| `server:sweep-source` | Deletes the old code of runner jobs of the installation. |

Each `server:read-*` action is not in the table:
`server:read-principals`, `server:read-access`, `server:read-tokens`,
`server:read-audit`, `server:read-settings`, `server:read-instances`,
`server:read-git-host` and `server:read-first-administrator`. A read-only action cannot raise a privilege, so a
group that holds one is not protected.

These built-in data roles protect a group when the grant is on the installation:

| Role on the installation | Protected | Why |
| --- | --- | --- |
| `viewer`, `auditor` | No | They read, and they keep their own saved views. |
| `secret-viewer` | Yes | It reads the secret values of each namespace. |
| `planner` | Yes | It starts plans, and a plan can use the credentials of a unit. |
| `writer`, `maintainer`, `admin` | Yes | They write the state of each namespace. |

The same role on one namespace does not protect the group. A custom role
protects the group when it holds a data action that is not in the next list.

These data actions on the installation do not protect a group:
`blueprint:read`, `changeorder:read`, `collection:read`,
`collection:read-access`, `job:read`, `namespace:read`,
`namespace:read-access`, `namespace:read-audit`, `namespace:read-gates`,
`namespace:read-runners`, `profile:read`, `unit:read`, `unit:read-access`,
`unit:read-outputs`, `view:create`, `view:delete` and `view:read`.

<a id="actions-that-give-access-in-every-namespace"></a>
Some of the data actions that protect a group also give access to other people
or workloads. A principal of the kind agent can never hold a role with one of
these actions, also not on one namespace.

| Action | What it gives in every namespace |
| --- | --- |
| `namespace:manage-access` | Grants roles on a namespace. |
| `collection:manage-access` | Grants roles on a collection. |
| `unit:manage-access` | Grants roles on a stack or a workspace. |
| `namespace:manage-principals` | Creates service principals of a namespace. |
| `namespace:manage-principal-tokens` | Makes the tokens of the service principals of a namespace. |
| `namespace:manage-trust-rules` | Writes the trust rules that let a workload act as a service principal. |

#### A group that the identity provider fills becomes protected

A new grant, or an upgrade of the server, can make a group protected that the
identity provider already fills. The members stay in the group. From then on:

- The server refuses each new add by the identity provider, and writes
  `group-claim:refuse-member`. It also writes this entry at each sign-in of a
  person who is already a member. That person stays a member.
- When the claims of a member no longer name the group, the server suspends the
  membership. It does not end it.
- A person who makes or rotates a service token, or makes or changes a trust
  rule, for a member needs a reach that covers the group. See
  [Service tokens for group members](#service-tokens-for-group-members).

Read `protectedBy` of the group to see the grant that is the cause. Then do one
of these:

- To let the identity provider fill the group again, set its trust with
  `PUT /api/server/groups/{id}/trust`. Your reach must cover the reach of the
  group. See
  [Trust the identity provider for a group](group-trust-identity-provider.md).
- To make the group not protected, revoke the grant. Give the role on each
  namespace that the group needs.
- To keep the group protected, add its members through
  `POST /api/server/groups/{id}/members`.

None of these restores a suspended membership. The member list shows a
suspended member like each other member. Find the suspended members in the audit
log: the action is `group-claim:suspend-member`. To give the rights back to such
a person:

1. Delete the membership with
   `DELETE /api/server/groups/{id}/members/{principal}`.
2. Add the person with `POST /api/server/groups/{id}/members`.

You then manage this membership. A later claim does not end it.

The server shows the `protected` flag on the group list and the group read.
The membership function of the server refuses an add by the identity provider
to a protected group. If it cannot check the group, it treats the group as
protected. A sign-in applies the group claims of the identity provider with
this function. While full sync is off, a claim for a protected group that is
not trusted adds no membership. The server
writes an audit entry with the action `group-claim:refuse-member` for it. To
let the identity provider add members to one protected group, or to every
group, see [Trust the identity provider for a group](group-trust-identity-provider.md).

The role `gate-breaker` does not protect a group. The identity provider can add
members to a group that holds it, and then the provider decides who holds the
break-glass pass. Grant that role to a person directly.

When the group claims of a person no longer name a protected group, the
server suspends the membership in that group. It does not end it. The person
loses the rights of the group at once, the server keeps the record of the
membership with the state `suspended`, and the server writes an audit entry
with the action `group-claim:suspend-member` and the reason
`the group is protected`. If the server cannot check whether the group is
protected, it suspends the membership, and the reason is
`the group is protected (the protection check failed)`. A later sign-in does not change a
suspended membership, also when the claims name the group again. The
suspension counts for the [mass removal alert](#the-mass-removal-alert), as an
ended membership does. The server keeps the last site administrator: when a
suspension would leave no site administrator that can sign in, the membership stays active and
the server writes `group-claim:refuse-member` with the reason
`the removal would leave no site administrator`. While
[full sync](group-trust-identity-provider.md#trust-the-identity-provider-for-every-group)
is on, the server ends the membership and does not suspend it.

A claim add also runs the cover check of a member add through the API. A group
can hold `principal:manage-tokens` on a service principal of the installation.
Such a group is protected, so a claim can add a member only when the group
trusts the identity provider, or while full sync is on. The reach of the person that the claim adds must
then cover the reach of that service principal. A disabled service principal
counts as if it were enabled. If the reach does not cover it, the claim adds no
membership, and the audit entry `group-claim:refuse-member` has the reason
`the member does not cover the reach of the group`. To let the person join,
give the person the grants that the service holds, or add the member through
`POST /api/server/groups/{id}/members` as a caller whose reach covers it.

The server does not create a grant of `token-manager` on a service principal of
a namespace. If a group holds such a grant, for example from an old backup, the
server refuses each add of a member, except one by the bootstrap administrator.
Revoke the grant to let members join.

A read that can return secret material stays sensitive. A secret setting, for
example the database URL or a credential, shows only whether it holds a value,
never the value.

An action that no family classifies fails the check closed. A read that
cannot check the group answers `500` with the code `server.internal`. It
never answers `protected: false`.

A rename moves the members from the old name to the new name, so it can lift
an access limit that names either name. Such a rename needs a site
administrator, a caller who holds every action of the installation (the
site-administrator role on the installation). See
[Manage group members](#manage-group-members).

A fresh sign-in is a sign-in that the server still accepts for a sensitive
change. If the sign-in is not fresh, the answer is `403` with the code
`mfa.fresh-step-required`. Sign in again and retry. A stored access token always gets this answer, so make these changes in the console.

### Close a group to the identity provider

A group carries the switch `closedToIdentityProvider`. The default is `false`:
the group is open. A `true` value marks the group as closed to the identity
provider.

A caller with `server:manage-groups` changes the switch with
`PATCH /api/server/groups/{id}`. To open a closed group, the caller also needs a
reach that covers the reach of the group, and `server:manage-sign-in` when the
group is protected. When the setting `freshAuthEnabled` is on, a request with the
value `false` needs a fresh sign-in, so make it in the console. To close a group needs none of these. The body holds the switch as
a JSON boolean:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X PATCH -H @- \
  -H "Content-Type: application/json" \
  -d '{"closedToIdentityProvider":true}' \
  https://dustpan.example.com/api/server/groups/grp-...
```

A value of another type gets `400` with the code `request.body-invalid`. A
change of the switch writes an audit entry for the group. The reason of the
entry names the new value: `the identity provider may add members: off` for a
closed group, and `the identity provider may add members: on` for an open one.
A call that names the current value again is not an error.

The membership function of the server refuses an add by the identity provider
to a closed group. A sign-in applies the group claims with this function. A
claim for a closed group adds no membership. The server writes an audit entry
with the action `group-claim:refuse-member` for it. A closed group stays closed
when it is also trusted from the identity provider.

## Manage group members

A member is a principal. The routes are these:

| Route | Action | Answer |
| --- | --- | --- |
| `GET /api/server/groups/{id}/members` | `server:read-principals` | `200`, a page ordered by subject |
| `POST /api/server/groups/{id}/members` | `server:manage-groups`, with a fresh sign-in | `201` with the member |
| `DELETE /api/server/groups/{id}/members/{principal}` | `server:manage-groups`, with a fresh sign-in | `204` |

An access limit is one forbid policy. A membership change can lift the
policy for the member, and then it needs a site administrator. The direction
of the change decides:

- An add of a member to a group that an `unless` clause names can lift the
  policy for that member.
- A delete of a member from a group that a `when` clause or the principal
  scope names can lift the policy for that member.

The delete of a group deletes all its members, so it counts as a delete of
each member. A rename moves the members from the old name to the new name,
so it can lift a policy that names either name. A rename runs the grants
check of the group too, so the caller must hold every action that the grants
of the group give. A caller who holds only
`server:manage-groups` gets `403` for a change that can lift a policy. A
change that can only add a policy, and a group that no access limit names,
keep the `server:manage-groups` check. When the server cannot read the group
or the limits, or a limit does not parse, only a site administrator can make
the change. The refusal names the limit, its scope and the group. The refusal
of a limit of a namespace that the caller cannot read does not name the
limit, but it shows that some access limit names the group.

An approval rule and the approval default of a namespace, a collection or a
unit name their approver groups by ID. An add of a member to such a group
makes the member an approver, so it needs a site administrator too. A delete
of a member, the delete of the group and a rename do not make an approver, so
they keep the `server:manage-groups` check. The refusal of an approval
default names its scope, because a scope holds one default.

Add a member:

Add a member in the console. The add needs a fresh sign-in. The body holds the principal ID:

```json
{"principalID":"prn-..."}
```


| Case | Status | Code |
| --- | --- | --- |
| The principal is already a member | `409` | `principal.already-exists` |
| The group or the principal does not exist | `404` | `principal.not-found` |
| The group is managed by a directory | `409` | `principal.managed-by-directory` |
| The principal is a housekeeping principal | `400` | `principal.reserved-subject` |

A housekeeping principal cannot be a member of a group. It holds only the
grants of its own task, and a membership gives it the grants of the group. The
server also refuses an ID that starts with `prn-housekeeping-` in any case. The
refusal writes an audit entry with the outcome `denied` on the membership. A
restore refuses a backup that holds a membership of a housekeeping principal,
and the server ignores such a membership when it checks an action. To
see what a housekeeping principal may do, read its access review (see
[Find the housekeeping principals](#find-the-housekeeping-principals)).

A membership gives the grants of the group. A group that holds a delegation
role, such as `token-manager`, on a service principal gives each member the
right to act as that principal. The add needs a caller that holds the reach of
that principal. Otherwise the answer is `403`. See
[Access tokens](access-tokens.md) for the reach.

A group that a directory manages does not take membership changes from this
API. Change the membership in the directory.

### Service tokens for group members

When you make or rotate a service token, or make or change a trust rule
for a service principal, your reach must cover each protected group of the
service principal. A trust rule gives the tokens of its principal, so the
server checks it as a token. This rule also applies if you hold
`principal:manage-tokens` on that principal. The server checks active
memberships again when it stores the token or the rule.

For example, a service principal gets `installation-operator` or `writer` on
the installation from a protected group. A token manager cannot use the grants of that principal
to pass the check. If the manager belongs to the same group, the group
gives the manager those actions directly.

If you lack an action, the server returns `403` with `token.outside-reach`.
The message names the group, the principal and the missing actions on
objects that you can read. The server stores no token and no rule. A
refused rotation leaves the old token unchanged, and a refused update leaves
the stored rule unchanged. Use
`GET /api/dustpan/v1/principals/{id}/access-review` to check the grants.

## The mass removal alert

The server counts the memberships that one source ends or suspends in a
rolling window. The count is for each source and for each group.

The server alerts the administrators when one source crosses a limit in the
window:

- the number of memberships that it ended or suspended:
  `principal.removalAlertCount`, 1 to 10000, default 10,
- the percent of the members of one group that it ended or suspended:
  `principal.removalAlertPercent`, 1 to 100, default 20.

`principal.removalAlertWindow` holds the window (1 minute to 24 hours, default
15 minutes), as a duration, for example `15m`. The three settings are
installation settings, see [The settings
API](../reference/settings-api.md) for how to read and change them.

A larger count or percent, and a shorter window, reduce security. Such a
change needs a fresh sign-in.

The alert writes three records:

- a notification of the type `membership.mass-removal` for the administrators,
- one audit entry with the action `principal:mass-removal-alert` in the scope
  of the installation,
- one warning log line.

Each record names the source, the group, the count of members, the percent and
the window. The server writes one alert for each source in each window, all
groups included, or a repeat when a write stops after the notification or two
writes race. The limits count the removals of each source on its own, so
removals that are spread across providers do not add up. A marker with a time
after the removal counts as no marker, and the server writes an audit entry
with the code `principal.removal-alert-marker-invalid`.

When the server cannot read a valid value of one of the three settings, it
fails closed. It does not use the defaults in place of the stored values:

- It still counts the removals, over the longest window of 24 hours, so that
  an alert can follow when the server can read the settings again.
- It decides no alert while it cannot read them.
- It writes one ERROR log line with the error, and one audit entry in the
  scope of the installation with the action `principal:mass-removal-alert`,
  the object `setting:principal.removalAlertCount`, the kind `security` and
  the outcome `failure`.
- It then records a failed alert, as the next paragraph says.

A store that keeps no removal log, no member count or no notification outbox
turns the alert off. The server then writes one WARN log line at start,
`removal alert: off`, that names each missing part. The built-in SQLite and
PostgreSQL stores keep all three.

When the alert cannot be written, the sign-in goes on, the server writes an
ERROR log line and an audit entry of the failed alert, and it tries the alert
again at the next removal of the source.

The server refuses a sign-in when it cannot store the membership changes of
its group claims. No session starts then.

## Errors on these routes

| Code | Status | Meaning |
| --- | --- | --- |
| `principal.invalid` | `400` | A kind, a subject, a page value or a group value is not valid. |
| `request.body-invalid` | `400` | The body is not one JSON object with the fields that the route accepts. |
| `request.body-too-large` | `413` | The body is larger than 16384 bytes. |
| `principal.unsupported` | `501` | The store keeps no principals. |

The request body is limited to 16384 bytes. The server refuses an unknown
field in a body.
