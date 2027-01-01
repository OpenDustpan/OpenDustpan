# Access tokens

This guide shows how to make, list, rotate and revoke access tokens. It covers
the three kinds of token, the expiry and the inactivity rules, the warnings
that a token gives before it expires, and the token policy of the installation.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

An access token is a secret string that a client sends as
`Authorization: Bearer <token>`. A token acts as its principal, with every
grant that the principal has. The server stores only a digest of the secret.
It shows the secret once, when the token is made or rotated.

The examples use `$TOKEN` for a token and the host `dustpan.example.com`.

A console session is the cookie `__Host-dustpan_session`, and a change sends the
`X-Dustpan-CSRF` header with it. The console sends both. A script that holds only an
access token cannot make or rotate a token, or change the token policy.

## The kinds of token

| Kind | Who holds it | Made by | Routes |
| --- | --- | --- | --- |
| Personal | A person, for the CLI or a script | The person, after a fresh sign-in | `/api/dustpan/v1/me/tokens` |
| Service | A service principal, for a machine | A caller with `principal:manage-tokens` on the service principal | `/api/server/service-tokens` and `/api/server/principals/{principal}/tokens` |

A workload does not get a stored token from these routes. A workload gets a
token from an exchange, and that token lasts for the time that the exchange
sets.

A token of one kind cannot be used on a route for the other kind. The answer is
`400` with the code `token.wrong-kind`.

For [job approvals](approval-rules.md#let-a-machine-approve), the server treats both kinds of token as a machine.
A requirement must name the principal by its ID in `machineIds`.

## Make a personal token

A person makes a personal token for itself. With the installation setting
`freshAuthEnabled` on, the create needs a fresh sign-in in the console. A token
cannot make another token. The answer is `403` with the code
`mfa.fresh-step-required`. The setting is off by default. With it off, the
server asks for no fresh sign-in, and an access token that holds the grant may
make a setting weaker.

A break-glass account cannot make a token. The answer is `403` with the code
`break-glass.no-access-token`: see
[No access token](break-glass-accounts.md#no-access-token).

Make the token in the console. A stored access token gets `403` with `mfa.fresh-step-required`. The body of the create is:

```json
{"name":"laptop-cli","expiresAt":"2027-06-30T00:00:00Z"}
```


The answer is `201` with the new token and its `secret`. Copy the secret now.
Later reads show no secret.

| Field | Rule |
| --- | --- |
| `name` | Required. At most 100 bytes. No control or format characters, and no leading or trailing spaces. |
| `expiresAt` | Optional, in RFC 3339. It must be after the time of the request, and within the maximum lifetime. Without it, the lifetime is 90 days, or the maximum lifetime if that is shorter. |

## List and read tokens

A person lists its own tokens with `GET /api/dustpan/v1/me/tokens`. An
administrator with `server:read-tokens` lists every token with
`GET /api/server/tokens`. A service principal's tokens are listed with
`GET /api/server/principals/{principal}/tokens`.

The own list takes these query values. Any other name, for example
`principal`, `limit` or `cursor`, gets `400` with the code `request.invalid-query`.
A `pageSize` that is not a number from 1 to 200 gets `400` with the code
`request.page-size-invalid`. A `status` that is not one of the three values, or
that appears more than once, gets `400` with the code `request.invalid-query`.

| Query | Meaning |
| --- | --- |
| `pageSize` | From 1 to 200. The default is 50. |
| `pageToken` | The `nextPageToken` of the page before. |
| `status` | `active`, `expiring` or `ended`. Without it, the list shows every token of the person. `ended` is a token that is expired, revoked or disabled. |

To find your own ended tokens, list them with `status=ended`:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "https://dustpan.example.com/api/dustpan/v1/me/tokens?status=ended"
```

`$TOKEN` is a token of yours that still works, because the server refuses an ended
token. If you have none, open the access tokens page in the console. The `status` of each token in the
answer says how it ended: `expired`, `revoked` or `disabled`.

The list always shows the tokens of the person that sends the request. No query
value shows the tokens of another person.

The own list is ordered with the newest token first. The answer has `tokens`
and `nextPageToken`. It has no `total`.

These query values work on the administrator lists:

| Query | Meaning |
| --- | --- |
| `status` | `active`, `expiring` or `ended`. `expiring` is an active token that expires within 14 days. `ended` is a token that is revoked, disabled or expired. Any other value gets `400`. |
| `principal` | On the administrator list, only the tokens of this principal. |
| `limit` | From 1 to 1000. The default is 100. |
| `cursor` | The `nextCursor` of the page before. |

The administrator lists are ordered with the newest token first. Each page shows
`total`, which counts every match, and `nextCursor`.

A token has these fields:

| Field | Meaning |
| --- | --- |
| `id` | The ID, with the prefix `tok-`. |
| `principalID` | The principal that holds the token. |
| `name`, `kind` | The name, and `personal` or `service`. |
| `status` | `active`, `expired`, `revoked` or `disabled`. |
| `createdAt`, `expiresAt`, `lastUsedAt` | The times. `lastUsedAt` is `null` until the first use. |
| `revokedAt`, `disabledAt` | The time of the revoke or the disable. |
| `expiresInDays` | The days left, rounded up, for an active token. A token in its last day answers 1. |
| `expiryWarning` | `none`, `soon` or `imminent`. See [Expiry warnings](#expiry-warnings). |
| `replacedBy` | The ID of the token that replaced this one, after a rotation. |
| `createdBy` | The principal that made the token. |

A personal token has no read route of its own, so use the list to find it.
An administrator reads one token with `GET /api/server/tokens/{id}`.

## Make a service token

A caller with `principal:manage-tokens` on the service principal makes its token in the
console. A stored access token gets `403` with `mfa.fresh-step-required`. The body of the service-token create is:

```json
{"principalID":"prn-...","name":"ci-deploy","expiresAt":"2027-06-30T00:00:00Z"}
```


The principal must be a service principal. For another kind, the answer is `400`.
Use the same body for the route under the principal, without `principalID`:

The principal token create uses the same fresh sign-in. The body is:

```json
{"name":"ci-deploy"}
```


Both routes answer `201` with the secret.

### No token for an external service principal

An external service principal is the account of an identity provider that a
service classification rule made a service principal. It gets no access token:
the server cannot check that the account is still active in its source. A create
and a rotation answer `409` with the code `principal.external-token`, and the
audit log has a denied entry. If a machine needs a token, make a service principal
with [`POST /api/server/principals`](principals-and-groups.md#create-a-principal)
and make the token for that one.

When a rule classifies a person, the server revokes the personal tokens of the
person. A token that belongs to an external service principal for another reason,
for example after a changed backup, does not sign in. The
[audit log](audit-log.md) has the reason `external service principal`.

### The reach of a service principal

A caller that holds `principal:manage-tokens` on the installation makes or
rotates a token of a service principal only when the reach of that principal
is inside the reach of the caller. The reach of a principal is the union of
its grants, the grants of its groups, and the grants of each service principal
that it can act as.

The server compares the two reaches. If the principal holds an action on an
object that the caller does not hold, the server refuses the change. The
answer is `403` with the code `token.outside-reach`. The message names the
principal and each action that the caller does not hold, with its object:

```
principal "prn-x" holds actions that you do not hold: server:backup on the installation
```

The message names an action and its object only when the caller holds the read
action of that object. All the other actions go into one phrase at the end
that says `objects that you cannot read`, so the message does not tell how many
objects the caller cannot read. The audit entry of the refusal names
every missing action with its object.

A grant of `principal:manage-tokens` on the service principal itself skips
the comparison with the full reach of that principal. It does not skip the
check of the [protected groups of the principal](principals-and-groups.md#service-tokens-for-group-members).
For each such group, the server counts only the actions that you hold
without a path through the service principal. A rotation follows the same
rule.

The same compare protects the grant that lets its holder act as the principal.
A grant of a delegation role, such as `token-manager`, on a service principal
needs a granter that holds the reach of that principal. A membership add to a
group that holds such a grant needs the same. Otherwise the answer is `403`,
and the change does not happen. The refusal names the principal only when the
caller holds `server:read-principals`. A revoke, and a removal of a member,
take access away, so they never run this compare.

### A service token ends when its maker loses access

The maker of a service token is the person or principal that made it. The
maker can act as the service principal through the token. So the server
revokes a service token when its maker has no path to
`principal:manage-tokens` on the service principal any more. A path is a
grant on the service principal or on the installation, to the maker or to a
group of the maker. A bootstrap admin token always has a path.

The server checks the makers after each of these changes:

- the revoke of a grant, also a grant to a group,
- the change of a role that drops `principal:manage-tokens`,
- the removal of a member from a group, and the delete of a group,
- the disable or the delete of the maker.

The server revokes each service token whose maker lost the last path, before
it answers the change. Each revocation writes an audit entry in the scope
`@server` with the subject `@server`, the action `principal:manage-tokens`,
the object of the token and this reason:

```text
the maker of the service token has no act-as path to its principal
```

The entry has four changes: `maker` is the subject of the maker, `makerId` is
the stable ID of the maker (empty for a bootstrap admin token), `cause` is
the action and the object of the change, and `causedBy` is the subject of the
caller of the change.

The server keeps the maker by its stable ID, not by its subject. A person who
is deleted and made again with the same subject is a new principal. It is not
the maker of the old token, so the old token has no path and the server
revokes it.

The server also checks the maker each time a service token is used. This
covers a path that ends in another way, for example a sync of the groups of
an identity provider. A token whose maker has no path is refused with `401`
and revoked, with the reason `the maker of the service token has no act-as
path to its principal at its use`. When the server cannot read the grants of
the maker, it refuses the token and keeps it.

A credential that must work after a person leaves the team does not depend on
a person. Use a trust rule instead: a workload gets its token from the
exchange of its own identity, with no maker. See
[Workload identity for CI](workload-identity.md).

## Revoke a token

A revoke answers `204`. The token stops working at once, and its record stays
for the history.

| Route | Action |
| --- | --- |
| `DELETE /api/dustpan/v1/me/tokens/{id}` | The person who owns the token, with `token:manage-own` |
| `DELETE /api/server/tokens/{id}` | `server:manage-tokens` for a personal token, or `principal:manage-tokens` on the principal for a service token |
| `DELETE /api/server/principals/{principal}/tokens/{id}` | `principal:manage-tokens` on the principal |

A person cannot revoke another person's token on its own routes. The answer is
`404`. `DELETE /api/server/tokens/{id}` checks an ID that does not exist as a
personal token. A caller who lacks `server:manage-tokens` gets `403` with the
code `access.denied`, not `404`. The own route `DELETE /api/dustpan/v1/me/tokens/{id}`
answers `404` with the code `token.not-found` for an unknown ID. Revoke a token that is already revoked gets `409` with the code
`token.ended`.

## Rotate a token

A rotation makes a new token, and it sets an end time for the old one.

Rotate the token in the console. A stored access token gets `403` with `mfa.fresh-step-required`. Rotation of a service token or a principal token has the same rule.


The routes are `POST /api/dustpan/v1/me/tokens/{id}/rotate` for a personal token,
`POST /api/server/service-tokens/{id}/rotate` for a service token, and
`POST /api/server/principals/{principal}/tokens/{id}/rotate` for a token of one
principal. Each answers `201`.

The new token keeps the name and the kind. The body takes these optional
fields:

| Field | Meaning |
| --- | --- |
| `oldTokenEndsAt` | When the old token stops working. It must be at or after now, and at or before the old expiry. |
| `expiresAt` | The expiry of the new token. Without it, the new token gets the default lifetime. |

Without `oldTokenEndsAt`, the old token works for 24 hours after the rotation,
or until its own expiry if that is earlier. Set `oldTokenEndsAt` to now to end
the old token at once. A token that is already replaced, or that is not active,
gets `409` with the code `token.ended`.

The answer holds the new token, with its `secret`, and `previous`, with the old
token and its end time.

## Expiry and inactivity

Each token has an expiry. The server refuses a token whose expiry is after the
maximum lifetime. Once the expiry passes, the token is expired and the server
refuses it. The server does not write a separate expired state.

A token that no one uses for a set period is disabled. The period is set by the
token policy, see [The token policy](#the-token-policy). A use is a request that the
server accepts with the token. The server writes `lastUsedAt` at most once a minute.
A token that was never used counts from its creation.

The disable applies to inactive tokens. The sweep also disables an inactive
person account when the policy allows it. The break-glass accounts and the
temporary administrators in use are exempt.

A token that the server refuses gets `401` with the code `auth.unauthenticated`.
The answer does not name the reason, so an expired, revoked, disabled or
replaced token look the same to the client, and the same as a value that no
token has. The server writes the reason in the audit log: see
[Refused access token entries](audit-log.md#refused-access-token-entries).
Only a person with the action `server:read-audit` can read it. If you do not
have this action, send the ID of the token and the time of the `401` to an
administrator.

## Expiry warnings

Check for an expiry warning in the API, the CLI or the console:

- The `expiryWarning` field of the token. The value is `soon` when 14 days or
  less are left, and `imminent` when 3 days or less are left. Otherwise it is
  `none`.
- The response header `Dustpan-Token-Expires-At` on each answer to a request
  that uses the token. The value is the expiry time in RFC 3339. The header is
  not set for the bootstrap administrator token or for a console session.
- The CLI prints one warning for each command when the header is present. The
  warning does not name the token.
- In the console, open **Access tokens**. The banner lists active tokens
  that expire within 14 days. Select **Expiring** to see
  the matching rows. If the count starts with “At least”, more tokens are
  on the next page.

To find your active tokens that expire within 14 days, use
`GET /api/dustpan/v1/me/tokens?status=expiring`. Check `expiresInDays` and
`expiryWarning` for each token. If the answer has a nonempty `nextPageToken`,
pass it as `pageToken` with the same filter to see the next page.

The server checks active personal access tokens each hour. It records a warning
for the owner in the notification outbox. The first level starts at 14 days
and the second at 3 days. Each check records only the current level, once
for each token and expiry time. A new token with 2 days left gets only the
second warning. After rotation, the checks skip the old token. They also
skip disabled or deleted owners and revoked, disabled or expired tokens.
A token that is revoked or rotated while a check runs can still get one
warning in the outbox. That warning names only the owner of the token, and for
a service token also its namespace.
The check runs as the housekeeping principal `housekeeping:token-sweep`. Its
grant gives it `server:manage-token-policy` on the installation. If that grant
is revoked, the check reads no token, records no warning and writes one audit
entry in the scope `@server` with the action `token:expiry-warning` and the
outcome `denied`. The next check runs after an hour and writes its own entry.

**This release sends no warning email.** Delivery needs a verified email
address for the owner, personal routing, an email sender and SMTP relay
settings. These are unavailable. The server creates no delivery record for
the warning. Service and exchange tokens get no warning email. A namespace can
send the warnings about the tokens of its service principals to a webhook or a
chat channel: see
[Get told before a service token expires](notification-destinations.md#get-told-before-a-service-token-expires).

If the access tokens page in the console
cannot load the warning banner, use the same request to check your tokens.

An administrator can list expiring tokens across the server:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "https://dustpan.example.com/api/server/tokens?status=expiring"
```

## The token policy

The token policy sets the lifetimes and the inactivity rules of the installation.
It has these routes:

| Route | Action | Answer |
| --- | --- | --- |
| `GET /api/server/token-policy` | `server:read-tokens` | `200` with the policy |
| `PATCH /api/server/token-policy` | `server:manage-token-policy`, with a fresh sign-in | `200` with the policy |
| `POST /api/server/token-policy/sweep` | `server:manage-token-policy` | `200` with the records that the sweep disabled |

The policy has these fields. A `PATCH` takes any subset of them:

| Field | Default | Range | Meaning |
| --- | --- | --- | --- |
| `maxLifetimeSeconds` | 31536000 (365 days) | 1 second to 100 years | The longest life of a new token. A later expiry is refused. A token made before a lower maximum keeps its expiry. |
| `inactivitySeconds` | 7776000 (90 days) | 0, or 1 hour to 100 years | The period without use after which a token is disabled. `0` turns the rule off. |
| `disableTokens` | `true` | `true` or `false` | Disable the inactive tokens. |
| `disableAccounts` | `true` | `true` or `false` | Disable the inactive person accounts. |
| `exchangeLifetimeSeconds` | 3600 | 60 to 86400 | The life of a token that a workload gets in an exchange. |
| `rotationOverlapSeconds` | 86400 (24 hours) | Read only | How long the old token of a rotation stays valid when the request names no end time. A `PATCH` that holds this field gets `400`. |
| `updatedAt` | `null` | Read only | The time of the last change. |

The field `disableBreakGlass` has no effect. A read of the policy still shows it,
and the value is always `false`. A `PATCH` accepts only `false`. A value of `true`
gets `400`.

Change the policy in the console. The change needs a fresh sign-in, so a stored access token
gets `403`. The body is:

```json
{"maxLifetimeSeconds":15552000,"inactivitySeconds":5184000}
```


The server runs the inactivity rule once an hour. To run it now, post to the
sweep route:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -X POST -H @- \
  https://dustpan.example.com/api/server/token-policy/sweep
```

The answer holds `tokens`, the IDs of the disabled tokens, and `principals`, the
accounts that were disabled. The sweep does nothing when `inactivitySeconds` is
`0`, or when both disable settings are `false`.

Each disabled record writes one entry in the audit log, with the reason. Each
change to the policy writes one entry, with the object `token-policy`.

## Session settings

The console session has its own settings, at `GET /api/server/session-policy`
and `PATCH /api/server/session-policy`. A session ends after 15 minutes without
activity, or after 12 hours in all. The fresh sign-in window of a sensitive
change is 900 seconds by default. The field `freshAuthSeconds` takes 60 to 900,
or `0`. Do not set `0` in this version: the server then refuses each change that
needs a fresh sign-in, also directly after a new sign-in. If `0` is
already set, set another window. When the server refuses that change too, restart
`opendustpan serve` with `--fresh-auth-enabled=false`, set the window, and restart
without the option.

No value of the window turns the check off. The installation setting
`freshAuthEnabled`, off by default, turns the check on for most of these changes.
See [The setting freshAuthEnabled](approval-rules.md#the-setting-freshauthenabled).

## Errors

| Code | Status | Meaning |
| --- | --- | --- |
| `auth.unauthenticated` | `401` | The token is unknown, expired, revoked, disabled or replaced. |
| `mfa.fresh-step-required` | `403` | A create or a rotation of a token, or a change of the token policy, needs a fresh console sign-in. An access token gets this answer. |
| `token.caller-not-person` | `403` | The caller has no person record. |
| `token.outside-reach` | `403` | The reach of the service principal is not inside the reach of the caller. |
| `token.not-found` | `404` | The token is unknown, or it belongs to another person. |
| `token.ended` | `409` | The token is revoked, replaced or not active. |
| `principal.external-token` | `409` | The principal is an external service principal, which gets no access token. Make a service principal with the API. |
| `token.already-exists` | `409` | The name or the secret is already used. |
| `token.unknown-kind` | `409` | The stored token has a kind that this version does not know. A read, a revoke or a rotation fails and the token stays as it is. The token never signs in. On the routes for your own tokens, only the owner of the token gets this answer. Any other person gets `token.not-found`. |
| `token.wrong-kind` | `400` | The route is for the other kind of token. |
| `request.invalid-query` | `400` | On `GET /api/server/tokens`, a `status` value that is not `active`, `expiring` or `ended`, or a `limit` that is not a number. `limit=0` also gets this code. On the own list, a query name other than `pageSize`, `pageToken` and `status`, or a `status` that is not `active`, `expiring` or `ended`. |
| `token.invalid` | `400` | On `GET /api/server/tokens`, a `limit` above 1000, or a `cursor` that is not a `nextCursor` of the server. |
| `request.page-size-invalid` | `400` | On the own list, a `pageSize` that is not a number from 1 to 200. |
| `access.denied` | `403` | The caller lacks the action of the route. A revoke of an unknown ID on `DELETE /api/server/tokens/{id}` gets this answer when the caller lacks `server:manage-tokens`. |
| `request.body-invalid` | `400` | The body is not valid, or the policy holds `disableBreakGlass`. |
| `auth.rate-limited` | `429` | Too many sign-in attempts. |
