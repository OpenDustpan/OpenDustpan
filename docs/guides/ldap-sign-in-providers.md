# LDAP sign-in providers in the API

A site administrator can add an LDAP directory as a sign-in provider through the
API, with no restart of the server. The sign-in works as in
[Sign-in with an LDAP directory](ldap-sign-in.md). That page also describes the
checks, the lockout, the subject and the groups.

Use the start flags of that page for one directory that the operator of the server
sets. Use the API for more directories, or when the administrator cannot change the
start of the server.

## What the operator sets first

The operator must list the bind password references for the directories that the
API may use. Set the private ranges only for directories at private addresses.

| Setting | Flag | Variable | Example |
| --- | --- | --- | --- |
| Bind passwords | `--stored-ldap-password-refs` | `DUSTPAN_STORED_LDAP_PASSWORD_REFS` | `ldaps://ldap.example.com=env:DUSTPAN_LDAP_PASSWORD_CORP` |
| Private ranges | `--stored-ldap-allowed-ranges` | `DUSTPAN_STORED_LDAP_ALLOWED_RANGES` | `10.20.0.0/16` |

### The bind passwords

The API never takes a bind password. A provider names a reference from the list of
the operator. Each entry of the list has the form `<directory URL>=<reference>`:

```
ldaps://ldap.example.com=env:DUSTPAN_LDAP_PASSWORD_CORP,ldaps://ldap.example.org:1636=file:/run/secrets/ldap
```

The server sends the password only to the directory of its entry. The scheme, the
host and the port of the provider must agree with the entry. A URL with no port
means port 636 for `ldaps://` and port 389 for `ldap://`. The URL has no wildcard. For a second directory with
the same password, add a second entry with the same reference.

An entry binds the password to the scheme, the host and the port of the directory. So an
entry with `ldaps://` never gives the password to the same host with `ldap://`. List
`ldaps://` URLs where the directory has them. The entry
does not bind the certificate authority: a caller with `server:manage-sign-in` sets it
with `caBundle` at a create and can change it later. So a create at a listed URL can also
send the bind password to a server that the owner of the network chooses. List a
reference only when you trust these callers and the network with the password. See
[Settings that need the reach of the people](#settings-that-need-the-reach-of-the-people).

An entry with `ldap://` gives the password after StartTLS. A connection with no TLS gets
it only when the installation setting `egress.allowPlainConnections` is on. With this
setting on, a site administrator can make a stored provider send its bind password in
clear text. The operator locks the setting off with
`DUSTPAN_ALLOW_PLAIN_CONNECTIONS=false`. The server reads the setting at a create, a
change and a rebind, and again before each bind.
An entry with no directory URL stops the start of the server.

A reference has one of these forms:

- `env:NAME` is a variable of the server. The server reads it at the start and then
  clears it. A new password needs a restart. A name that starts with `DUSTPAN_`
  must start with `DUSTPAN_LDAP_PASSWORD_`.
- `file:/path` is a file with an absolute path. The server reads it at each sign-in,
  so a new password in the file needs no restart.

A server that follows a referral could send the password to another host. This server
follows no referral.

A sign-in is refused when the variable or the file is empty, missing or too large.

### The private ranges

By default, a provider reaches public addresses only. The operator can open private
ranges, for example `10.20.0.0/16`. The API shows the ranges in
`ldap.allowedRanges` and refuses a body that sets them. The server always refuses a
loopback address, a link-local address and a cloud metadata address.

## Add a provider

You need the action `server:manage-sign-in`. When `freshAuthEnabled` is on, you also
need a console session with a recent sign-in.

```sh
curl -X POST "$SERVER/api/server/sign-in-providers" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"id":"corp-ldap","mode":"ldap","displayName":"Corp directory",
       "ldap":{"url":"ldaps://ldap.example.com",
               "bindDn":"cn=dustpan,ou=services,dc=example,dc=com",
               "bindPasswordRef":"env:DUSTPAN_LDAP_PASSWORD_CORP",
               "baseDn":"ou=people,dc=example,dc=com",
               "userFilter":"(&(objectClass=person)(uid={user}))",
               "subject":"entryUUID","emailAttribute":"mail","nameAttribute":"cn"}}'
```

The answer is `201` with the provider. The provider works at once: a person can
sign in through `POST /api/dustpan/v1/sign-in/providers/corp-ldap/password`.

The server checks the settings, but it does not connect to the directory. Sign in
one time to test the provider.

## Settings

| Field in `ldap` | Default | Rule |
| --- | --- | --- |
| `url` | (required) | `ldaps://host[:port]` or `ldap://host[:port]`. You cannot change it. See [Move to another directory](ldap-sign-in.md#move-to-another-directory). |
| `subject` | `entryUUID` | `entryUUID` or `objectGUID`. You cannot change it. |
| `bindDn` | (required) | The DN of the service account. |
| `bindPasswordRef` | (required) | A reference that the operator listed for this `url`. |
| `baseDn` | (required) | The base of the user search. |
| `userFilter` | (required) | Holds `{user}` at least once. |
| `userNameAttribute`, `emailAttribute`, `nameAttribute` | (empty) | Optional. |
| `startTLS` | `false` | Starts TLS on an `ldap://` URL. It changes nothing with `ldaps://`. |
| `caBundle` | (system roots) | The certificate authorities of the directory as PEM text, at most 64 KiB. The server refuses a bundle with a private key. No setting turns the certificate check off. |
| `disabledAttribute`, `disabledMask`, `disabledValues` | (empty) | See [Disabled persons](ldap-sign-in.md#disabled-persons). `disabledMask` is a decimal number as text. |
| `groups` | `off` | `off`, `search` or `memberOf`. |
| `groupBaseDn`, `groupFilter`, `groupMemberAttribute`, `groupMemberOfAttribute`, `groupNameAttribute` | (empty) | See [Groups](ldap-sign-in.md#groups). |
| `subjectFailureLimit` | `5` | 1 to 100. See [Lockout](ldap-sign-in.md#lockout). |

## Change a provider

Send only the fields that change, and the version of your last read:

```sh
curl -X PATCH "$SERVER/api/server/sign-in-providers/corp-ldap" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"version":1,"ldap":{"emailAttribute":"mail"}}'
```

A change applies to the next sign-in. The server refuses another `url` and another
`subject` with `409`, because each person would become a different account. To move
people to another directory, use the
[rebind](ldap-sign-in.md#move-to-another-directory). Before the rebind, the operator
adds an entry with the new directory URL and the stored reference to
`--stored-ldap-password-refs`, and restarts the server. Without this entry, the rebind
is refused with `409` and changes nothing.

After the rebind works, the operator deletes the entry with the old directory URL and
restarts the server. A restore of an older backup brings the old URL back into the
provider. With the old entry, the server would then send the password to the old
directory, which another party may control by then.

Two providers cannot have the same directory URL. One person would get two accounts.
This includes a provider of the flags. The server refuses to start with
`--ldap-url` at the directory of a stored provider that has another ID, and the
error names both IDs. The server also refuses a create or a rebind at the
directory of another ID that has people. To keep these people, create the stored
provider with the ID that they have.

### Settings that need the reach of the people

A site administrator can change `caBundle`. Whoever holds a key of a certificate
authority in it, and can redirect the connection, can answer as the directory. This
party gets the bind password and can sign in as each person of the provider. `baseDn`
and `userFilter` decide which entry a user name matches. The disabled settings decide
whether a person who is disabled in the directory can sign in. The group settings decide
which groups a sign-in gives.

So a create and a change of a field in `ldap` have the rule of a rebind. Only `userNameAttribute`,
`emailAttribute` and `nameAttribute` are free in a change, because they give texts that people read.
The fields outside `ldap`, for example `displayName`, are free too, with one exception.
A change of `enabled` or `autoCreate` from `false` to `true` has the rule of a rebind, and a disable is free.
An ID can have people before the create, for example when an administrator made
the people first, or when the server now runs without the `--ldap-*` settings of this ID.
The caller must hold each action that a person of the provider holds, also
through their groups and through each group that the provider maps. Else the answer is
`403`, nothing changes, and a denied audit entry names the missing actions.

The audit entry of the change has the old and the new value. For `caBundle`, it has the
SHA-256 fingerprint of each certificate, sorted, for at most 8 certificates. For more
certificates it also has their number and the SHA-256 digest of the bundle. An empty
bundle is `system roots`. When a change makes the bind password go over a connection with
no TLS, the entry has `ldap.bindPasswordTransport` with the new value `clear text`. The
entry of a rebind has it too.

## Disable or delete a provider

`{"version":1,"enabled":false}` disables a provider and ends the sessions of its
people in the same transaction.

A delete is refused with `409` while principals of the provider exist. The error says
how many. Disable the provider instead, or delete the principals first. The server
keeps the directory URL of a deleted ID, so a new provider with that ID and another
URL is refused.

## What the administrators see

Each create, change, disable and delete of an LDAP provider writes an audit entry and
sends the notification `sign-in-provider.changed` to the administrators. The
notification names the caller, the provider and the settings that changed. It never
holds a value of a setting: read the values in the audit entry. A rebind sends
`sign-in-provider.rebound` instead.

A refused create, change or rebind writes an audit entry too. Its reason is the error
code of the answer, or the missing actions. It has the directory URL of the request as
`refusedURL`. A URL with a user name, a password, a path or a query is not in the entry.

## When a sign-in fails

The person gets no detail. The audit log holds the reason. The usual causes are:

- The address of the directory is private and is not in the ranges of the operator.
  The audit entry names `--stored-ldap-allowed-ranges`.
- `--stored-ldap-password-refs` has no entry with the directory URL and the reference
  of the provider.
- The connection has no TLS and `egress.allowPlainConnections` is off. The answer is
  `503` `sign-in.unavailable`, and the audit entry names the setting.
- The password file is missing, or the variable was empty at the start.
- The certificate of the directory does not match `caBundle` or the host name.
- The server cannot read the provider or its settings. The answer is `503`
  `sign-in.unavailable`. For damaged settings, `GET` shows `settingsRefused`.
- The provider does not exist or is off. The answer is the one of a wrong password.

The server limits the entries of the last two causes for each source address, so many
requests do not fill the audit log.
