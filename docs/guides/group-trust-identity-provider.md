# Trust the identity provider for a group

This guide shows how to let the identity provider add members to one protected
group, and how to stop it again.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A protected group is a group that holds a sensitive action on the installation,
or a data role there with an action that `viewer` and `auditor` do not hold, for
example `writer`.
The server refuses each add of a member by the identity provider to such a
group. See [Groups](principals-and-groups.md#groups) for the exact rule. When
you mark the group as trusted from the identity provider, the server accepts
these adds.

Trust gives the identity provider the right to hand out each right of the
group. A person who can change the groups in the identity provider can then get
the rights of this group.

The trust stays when the rights of the group change. A new grant on the
installation, or on a principal of it, to a trusted group that is protected needs
a new decision. See
[Give a sensitive role to a group](roles-and-grants.md#give-a-sensitive-role-to-a-group).
Three changes ask for no new decision: a change of a custom role that the group
holds, a grant to a service principal that the group can act as, and a grant to
the group in a namespace. Before you
make such a change, read `identityProviderTrust` and end the trust if you do not
want the identity provider to hand out the new rights.

A group with only the role `gate-breaker` is not a protected group. So the
identity provider can add members to it with no trust, and then the provider
decides who can
[pass a gate in error](gate-break-glass.md#give-a-person-the-action). Grant that
role to a person directly.

A site administrator does not hold that pass. So the server refuses the trust when
the members of the group can act as a service principal that holds it, also when
the group has a grant of its own. The answer
names the grant to revoke first.

An add needs a mapping from a group name of the identity provider to the group.
No route to write a mapping exists yet. See
[Mappings](ldap-sign-in.md#mappings).

## Mark a group as trusted

The change needs these three things:

- The action `server:manage-sign-in` on the installation.
- A reach that covers the reach of the group. You must hold each action that a
  member of the group gets. This includes the actions of each service principal
  that a member can act as.
- A fresh sign-in, when the setting `freshAuthEnabled` is on. The setting is off
  by default. When it is on, make the change from a console session, because an
  access token gets `403` with `mfa.fresh-step-required`.

Send the request with no body:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X PUT -H @- \
  https://dustpan.example.com/api/server/groups/grp-.../trust
```

The answer is `204`. A second call is not an error. It stores the new caller and
the new time.

## Read the trust

`GET /api/server/groups/{id}` and `GET /api/server/groups` show the trust in
`identityProviderTrust`:

| Field | Meaning |
| --- | --- |
| `setBy` | The subject of the caller who marked the group as trusted. |
| `setAt` | The time of the change, as an RFC 3339 string in UTC. |

`identityProviderTrust` is `null` when the group is not trusted. In the answer to
a create or a change of a group, it is also `null` when the server stored the
change but could not read the group afterward. Read the group again to see the
trust.

## End the trust

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X DELETE -H @- \
  https://dustpan.example.com/api/server/groups/grp-.../trust
```

The answer is `204`. The call needs the same action, reach and fresh sign-in.
For this call, the grants of a disabled service principal that the group acts as
do not count. For a new trust they count, because the server can enable the
principal again. The right of the group to act as the principal counts for both.
The members of the group stay. The server refuses the next add by the identity
provider when the group is protected.

## Trust the identity provider for every group

Full sync trusts the identity provider for every group of the installation. The
key is `principal.fullSync` in the settings of the installation. The default is
`false`.

While full sync is on:

- The identity provider can add members to each protected group, also to the
  group of the site administrators. No group needs its own trust.
- Each removal by the identity provider is final. The server ends the membership
  and does not suspend it. The server still keeps the last site administrator. It
  does not change a membership that a person added, that is pinned or suspended,
  or that comes from another provider.
- The API still shows `identityProviderTrust` as `null` for a group that no person
  trusted. Read `principal.fullSync` in the settings to see that full sync is on.

Only a site administrator can change the setting. The caller must hold each
action of the role `site-administrator`. When the setting `freshAuthEnabled` is
on, the change also needs a fresh sign-in, to turn full sync on and to turn it
off.

Read the revision of the settings from the `ETag` header, then send it in
`If-Match`:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -D - -o /dev/null -H @- \
  https://dustpan.example.com/api/dustpan/v1/settings

printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X PATCH -H @- \
  -H 'Content-Type: application/merge-patch+json' \
  -H 'If-Match: "4"' -H "Idempotency-Key: $(uuidgen)" \
  -d '{"principal.fullSync": true}' \
  https://dustpan.example.com/api/dustpan/v1/settings
```

To turn full sync off, send `false`. The members stay. A protected group that is
not trusted refuses the next add again. A removal that was final stays final.

A flag, an environment variable and the configuration file cannot set the key. A
restore keeps the current value and never takes the value of the backup. After a
restore to a new installation, full sync is off. Turn it on again if you need it.

## What trust does not change

While full sync is on, these points are true too, except the point about a
removal.

- A closed group stays closed. When `closedToIdentityProvider` is `true`, the
  server refuses each add by the identity provider, also for a trusted group. To
  open a closed group again, the reach of the caller must cover the reach of the
  group. For a protected group, the caller also needs `server:manage-sign-in`.
- The reach of the member still counts. When the group can act as a service
  principal, the server adds a person only if the reach of the person covers
  the reach of that service principal.
- A removal from a protected group still suspends the membership. It does not
  end it. Full sync changes this.
- A suspended membership stays suspended. When the identity provider names the
  group again, the server changes nothing and writes no entry.
- A group that you delete and make again is a new group. It is not trusted.
- A group that a directory manages takes no trust. The answer is `409`.

## The audit log

| Event | Action | What the entry holds |
| --- | --- | --- |
| The trust of a group changes | `server:manage-sign-in` | The group, the caller, the time, and the change `trustedFromIdentityProvider` with the old and the new value, `on` or `off` |
| The server refuses a trust change | `server:manage-sign-in` | The caller and the outcome `denied` or `failure`. For a reach that does not cover the group, the reason names the missing actions. |
| The identity provider adds a member because the group is trusted | `group-claim:add-member` | The group and the change `trustedBy` with the subject that marked the group |
| Full sync changes | `server:manage-settings` | The caller, and the change `principal.fullSync` with the old and the new value |
| The identity provider changes a protected group because full sync is on | `group-claim:add-member` or `group-claim:remove-member` | The group, the reason, and the change `fullSync` with the value `on` |
| The server refuses an add | `group-claim:refuse-member` | The group and the reason |

## Errors

| Code | Status | Meaning |
| --- | --- | --- |
| `request.body-invalid` | `400` | The request has a body. Send no body. |
| `mfa.fresh-step-required` | `403` | The sign-in is not fresh. Sign in again and retry. |
| `principal.not-found` | `404` | The group does not exist. |
| `principal.managed-by-directory` | `409` | A directory manages the group. |
| `principal.unsupported` | `501` | The server has no store of groups, or it cannot check the reach of the caller. |

A caller without the action, or with a reach that does not cover the group, gets
`403`. For the reach, the message names the group and not the missing actions.
The audit entry names them.
