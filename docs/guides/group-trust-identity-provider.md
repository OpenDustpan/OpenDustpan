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

The trust stays when the rights of the group change. The server checks your reach
only when you set the trust. If a person later gives the group a stronger role,
the identity provider can hand out that role too. Before you give a role to a
group, read `identityProviderTrust` and end the trust if you do not want this.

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
curl -s -X PUT -H "Authorization: Bearer $TOKEN" \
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
curl -s -X DELETE -H "Authorization: Bearer $TOKEN" \
  https://dustpan.example.com/api/server/groups/grp-.../trust
```

The answer is `204`. The call needs the same action, reach and fresh sign-in.
For this call, the grants of a disabled service principal that the group acts as
do not count. For a new trust they count, because the server can enable the
principal again. The right of the group to act as the principal counts for both.
The members of the group stay. The server refuses the next add by the identity
provider when the group is protected.

## What trust does not change

- A closed group stays closed. When `closedToIdentityProvider` is `true`, the
  server refuses each add by the identity provider, also for a trusted group.
- The reach of the member still counts. When the group can act as a service
  principal, the server adds a person only if the reach of the person covers
  the reach of that service principal.
- A removal from a protected group still suspends the membership. It does not
  end it.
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
