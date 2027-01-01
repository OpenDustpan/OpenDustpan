# Sign-in with an LDAP directory

This guide shows how the server checks the user name and the password of a
person at an LDAP directory, for example OpenLDAP or Active Directory. It
gives each setting of an LDAP sign-in provider, the TLS rules, the choice
of the subject, the lockout, and the groups.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

This guide sets one LDAP provider in the configuration of the server: flags,
environment variables or keys of the configuration file. To add LDAP providers
through the API, see [LDAP sign-in providers in the API](ldap-sign-in-providers.md).

## Set up a provider

Give the server the URL, the provider ID, the service account, the base DN
and the user filter:

```sh
export DUSTPAN_LDAP_BIND_PASSWORD_FILE=/run/secrets/ldap-bind-password
opendustpan serve \
  --public-url https://dustpan.example.com \
  --ldap-url ldaps://ldap.example.com \
  --ldap-provider corp-ldap \
  --ldap-display-name "Corp directory" \
  --ldap-bind-dn cn=dustpan,ou=services,dc=example,dc=com \
  --ldap-base-dn ou=people,dc=example,dc=com \
  --ldap-user-filter '(&(objectClass=person)(uid={user}))'
```

The same settings in the configuration file. Each key is the flat file key
of a setting, with a dot in its name. The file takes no nested map: a nested
`ldap:` block stops the start with the error `config file key has no
setting: "ldap"`.

```yaml
ldap.url: ldaps://ldap.example.com
ldap.provider: corp-ldap
ldap.displayName: Corp directory
ldap.bindDN: cn=dustpan,ou=services,dc=example,dc=com
ldap.baseDN: ou=people,dc=example,dc=com
ldap.userFilter: (&(objectClass=person)(uid={user}))
```

The password of the service account comes only from the variable
`DUSTPAN_LDAP_BIND_PASSWORD`, or from the file that
`DUSTPAN_LDAP_BIND_PASSWORD_FILE` names. No flag and no key of the
configuration file takes it, because a process list shows each flag. The
file must be readable by its owner only. The server clears the variable
`DUSTPAN_LDAP_BIND_PASSWORD` after it reads it, so a child process does not
get the password. The server keeps each space of the password. From the
file, it ignores one line ending at the end of the file. The server
refuses a password with a control character or a hidden character, such as
a byte order mark, and a password that is not valid UTF-8.

The sign-in needs a public URL with HTTPS. The server checks each setting
when it starts, and does not start with a setting that is not valid. Only a
server with the `api` component reads the LDAP settings. [Configuration
reference](../reference/configuration.md) gives each flag, variable and
key.

The list of the sign-in providers, `GET /api/server/sign-in-providers`,
shows the provider with the source `static`, the mode `ldap` and the
effective value of each LDAP setting. It shows the lockout limit as
`subjectFailureLimit`, and the layer that sets it as
`subjectFailureLimitSource`: `flag`, `env`, `file` or `default`. It shows
the CA file as `caFile`, the disabled mask as `disabledMask` (a decimal
text, empty when no mask is set) and the disabled values as
`disabledValues`. It shows `"bindPasswordSet": true`, never the password.

## Sign in

A person signs in with one call:

```sh
curl -X POST "$SERVER/api/dustpan/v1/sign-in/providers/corp-ldap/password" \
  -H "Content-Type: application/json" \
  -d '{"userName": "alice", "password": "<password>"}'
```

| Answer | Meaning |
| --- | --- |
| `204` | The server signed the person in. The answer sets the session cookie of the console. |
| `401` `sign-in.failed` | The server refused the sign-in. The text is "The user name or the password is wrong.", the same as for a local user. |
| `400` `request.body-invalid` | The body is not a JSON object of this route. |
| `403` `sign-in.other-site` | The request comes from another site. Open the server at its public URL. |
| `415` `request.content-type-unsupported` | The media type of the request is not `application/json`. |
| `429` | The source address has too many failed sign-ins. Try again later. |
| `503` `sign-in.unavailable` | The provider is not available: for example, the directory does not answer, the server cannot read the provider, or the connection has no TLS. The text names no cause. The audit log has the cause. |

Each of these refusals gets the same `401` answer: a wrong password, an
unknown user, a locked name or person, a disabled person and an unknown
provider. So the answer does not tell that a user or a provider exists. The audit entry of
the sign-in holds the real reason.

Each `401` and each `400` counts against the source address. A `503` does
not count, because the person did not cause it. A `403` and a `415` do not
count: the server gives them before it reads the body.

At the first sign-in of a person, the server makes a principal with no
grant and no group. With `--ldap-no-auto-create`, the server refuses the
sign-in of a person who has no principal yet.

## How the check works

At each sign-in, the server does these steps on one connection:

1. It connects to the directory with TLS.
2. It binds with the service account.
3. It searches for the person with the user filter, below the base DN.
4. It reads the subject of the entry that it found.
5. It counts the attempt on that subject, so that each form of a user name
   counts on the same person.
6. It binds as the DN of that entry with the password that the person
   typed. The directory checks the password. The server never reads or
   compares a password hash.
7. It binds again with the service account and reads the groups, when
   groups are on.

When the search finds no entry, the server still sends one bind, with a
random DN below the base DN and a random password. So an unknown user and
a wrong password take about the same time.

The server refuses the sign-in in these cases:

- The password is empty. An empty password makes an unauthenticated bind,
  and many directories accept that bind. The server sends no bind.
- The user name is empty, longer than 256 bytes, or has a control
  character.
- The search finds no entry, or the directory refuses the password. The
  person gets the same answer for both, so the answer does not tell that
  a user exists.
- The search finds two or more entries.
- The directory answers with a referral. The server never follows a
  referral, because a referral can send the password to another server.
- The directory answers that the search is over its size limit. The server
  never uses a part of an answer.
- The directory does not answer in 10 seconds, or the read of the groups
  takes more than 30 seconds.
- The entry of the person is outside the base DN.

## Lockout

The server counts each failed sign-in of the provider on two keys: the user
name that the person typed, and the subject of the person when the search
found the entry.

- 10 failures in a row of one user name from one source address prefix lock
  that pair for 30 minutes.
- `ldap.subjectFailureLimit` failures in a row of one person from every
  source lock the person for every source. The default is 5, and the range
  is 1 to 100. The flag is `--ldap-subject-failure-limit`, the variable is
  `DUSTPAN_LDAP_SUBJECT_FAILURE_LIMIT`, and the file key is
  `ldap.subjectFailureLimit`. A value outside the range stops the start and
  names the setting.
- 100 failures in a row of one user name from every source lock the name
  for every source. This count stays at 100.

A later lock lasts twice as long as the one before it, up to 24 hours. After
24 hours with no lock, the next lock lasts 30 minutes again.

While a lock holds, the sign-in is refused with the same `401
sign-in.failed` answer as a wrong password, and no password reaches the
directory. The audit entry holds the real reason. The lock applies to the
sign-in of the LDAP provider only. It does not lock a local user, and it does
not change the sign-in with an OpenID Connect provider.

The lockout has a risk: with the default of 5, a person who knows a user
name can lock that person out of the LDAP sign-in from one network. An
administrator cannot unlock the person yet. The lock ends by time: 30
minutes for the first lock, and longer for a lock that follows.

## Settings

| Setting | Flag | Example | Rule |
| --- | --- | --- | --- |
| URL | `--ldap-url` | `ldaps://ldap.example.com` | `ldaps://host[:port]` or `ldap://host[:port]`. No path, query or user information. |
| Provider ID | `--ldap-provider` | `corp-ldap` | 1 to 32 lower-case letters, digits and hyphens. Never change it after the first sign-in. |
| Name in the console | `--ldap-display-name` | `Corp directory` | Optional. Empty uses the provider ID. |
| StartTLS | `--ldap-start-tls` | `false` | Starts TLS on an `ldap://` URL. Not allowed with `ldaps://`. |
| CA bundle | `--ldap-ca-file` | (system roots) | A PEM file of the certificate authorities of the directory. |
| Allowed ranges | `--ldap-allowed-ranges` | `10.20.0.0/16` | Optional. See "Network". |
| Bind DN | `--ldap-bind-dn` | `cn=dustpan,ou=services,dc=example,dc=com` | The DN of the service account. |
| Bind password | (none) | (no default) | Only from `DUSTPAN_LDAP_BIND_PASSWORD` or `DUSTPAN_LDAP_BIND_PASSWORD_FILE`. |
| Base DN | `--ldap-base-dn` | `ou=people,dc=example,dc=com` | The base of the user search. |
| User filter | `--ldap-user-filter` | `(&(objectClass=person)(uid={user}))` | Holds `{user}` at least once. |
| User name attribute | `--ldap-user-name-attribute` | `uid` | Optional. Empty gives no user name. The server never uses the typed name as the user name of the directory. |
| Email attribute | `--ldap-email-attribute` | `mail` | Optional. |
| Name attribute | `--ldap-name-attribute` | `cn` | Optional. |
| Subject | `--ldap-subject` | `entryUUID` | `entryUUID` or `objectGUID`. See "Subject". |
| Subject failure limit | `--ldap-subject-failure-limit` | `5` | 1 to 100. The count of one person from every source locks the person after this limit. See "Lockout". |
| Disabled rule | `--ldap-disabled-attribute`, `--ldap-disabled-mask`, `--ldap-disabled-values` | `userAccountControl`, mask `2` | Optional. See "Disabled persons". |
| Groups | `--ldap-groups` | `off` | `off`, `search` or `memberOf`. See "Groups". |

The server replaces each `{user}` in the user filter with the user name.
It escapes the user name first (RFC 4515), so a user name such as
`*)(uid=*` is one value, not a filter. The server also checks that the
filter with the user name has the same items as the filter with a plain
value. It refuses a user name that changes the filter. It does the same
check on each group filter.

The server builds each DN that it sends again from its parts. It escapes
each value (RFC 4514), so a value of the directory cannot add a part to a
DN.

The server never shows the bind password in a log, an error or an audit
entry.

## TLS

Use `ldaps://`, or `ldap://` with StartTLS. The server checks the
certificate of the directory against the CA bundle and the host name of
the URL. It requires TLS 1.3 by default. For an older directory, see
[Allow TLS 1.2 for one directory server](allow-tls12-one-directory-server.md).

The server refuses a connection with no TLS, unless the setting in
[Plain connections](#plain-connections) is on. A sign-in then answers 503
with a text that names no cause. The audit entry names the cause and the setting. A loopback address does not
change this: the server always refuses a connection to a loopback address
(see [Network](#network)).

## Network

The server checks the address of each connection when the connection opens,
after the name lookup. By default, a connection reaches public addresses
only. For a directory on a private network, set the ranges of that network
with `--ldap-allowed-ranges`, for example `10.20.0.0/16`. A range opens
private-network addresses only: RFC 1918 and unique local addresses. An
IPv4 range has at least 8 bits, and an IPv6 range has at least 32 bits. The
server always refuses loopback, link-local, cloud metadata, unspecified and
multicast addresses, also inside a range. So the URL of a provider cannot
reach an address that these rules refuse.

## Plain connections

The setting `egress.allowPlainConnections` allows a connection with no TLS
to a directory. It is off by default. It applies
to the provider of the `--ldap-*` settings and to the
[providers of the API](ldap-sign-in-providers.md). The same
setting allows an SMTP connection with no TLS.

Read the revision from the `ETag` header of `GET /api/dustpan/v1/settings`.
Set it with one call. The route needs the header `Idempotency-Key`, a new
random key for each change. Without it, the answer is `400`
`request.idempotency-key-required`.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X PATCH "$SERVER/api/dustpan/v1/settings" \
  -H @- \
  -H "Content-Type: application/merge-patch+json" \
  -H 'If-Match: "<revision>"' \
  -H "Idempotency-Key: $(uuidgen)" \
  -d '{"egress.allowPlainConnections": true}'
```

An LDAP bind then sends the password of the service account and the
password of each person over the network with no encryption. Set the
setting only in a trusted network. The change makes the installation less
secure, so it needs a fresh authentication. With this setting on, a site administrator can
make a stored provider send its bind password in clear text.

To lock the setting off, the operator sets `DUSTPAN_ALLOW_PLAIN_CONNECTIONS=false` and
restarts the server.

OpenDustpan Cloud locks the setting off. It sets the variable
`DUSTPAN_ALLOW_PLAIN_CONNECTIONS` to `false`, so the API refuses a change
with the error code `settings.locked`. The flag `--allow-plain-connections`,
the variable and the file key `egress.allowPlainConnections` lock the
setting the same way.

The setting turns off no check of a connection with TLS. Each certificate
check stays.

## Subject

The subject identifies the person in the server. It must not change when
the person changes a name or an email. The server never uses the DN, the
`uid` or the email as the subject.

The server accepts only `entryUUID` and `objectGUID` as the subject
attribute. The directory sets each of them once and does not change it. The
comparison ignores case. The server refuses every other name, for example the
DN, `uid`, `mail`, `cn`, `employeeNumber`, `nsUniqueId` and `ipaUniqueID`, and
it refuses an OID. A directory that gives neither attribute does not work with
this sign-in. The server refuses a name with a space at its start or its end.
It does not remove the space for you.

The start stops with an error that names the two accepted values, for example:

```text
--ldap-subject: the subject attribute is not allowed: "nsUniqueId" is not on the list, so use entryUUID or objectGUID
```

The start also stops when the subject names the same attribute as the user
name, the email or the person name (`--ldap-name-attribute`).

| Subject | Directory | Text form |
| --- | --- | --- |
| `entryUUID` | OpenLDAP, 389 Directory Server and others (RFC 4530) | The UUID in lowercase, for example `6ba7b810-9dad-11d1-80b4-00c04fd430c8`. |
| `objectGUID` | Active Directory | The GUID text that Active Directory shows, in lowercase. |

For `objectGUID`, the first three groups of the text come from the bytes in
little-endian order, and the last two groups come in the order of the bytes.
The bytes `01 02 03 04 05 06 07 08 09 0a 0b 0c 0d 0e 0f 10` give the text
`04030201-0605-0807-090a-0b0c0d0e0f10`.

The server refuses the sign-in when the entry has no value or two values of
the subject attribute, when the value has the wrong form, or when the value has
only zeros.

You cannot change the subject attribute of a provider ID. Each person would get a
new subject, which is a new principal with no grant and no group. The server
records the attribute at its first start with the ID, and a start with another
one stops with an error. Set `--ldap-subject` back, or use a new
`--ldap-provider`.

## Directory binding

The server records the directory URL of each LDAP provider ID at its first
start. A later start that gives a recorded provider ID another URL stops
before it serves. The error names the provider ID, the recorded URL and
the URL in the configuration. The URL is part of the identity of each
person, because the subject of a person is `<provider ID>:<subject>`
and does not hold the directory.

The server compares the URLs in this form:

- The scheme and the host have lowercase letters. The server changes only
  the letters A to Z. A host name with another letter keeps it, so
  `BÜCHER.example` and `bücher.example` are different directories. An IPv6
  zone keeps its case, so `[fe80::1%25eth0]` and `[fe80::1%25ETH0]` are
  different directories.
- A trailing dot after the host is removed.
- An IP address has its canonical form, so `[::1]` and `[0:0::1]` are the
  same address.
- The port is a number. The server removes the default port: 636 for
  `ldaps` and 389 for `ldap`. So `ldaps://h`, `ldaps://h:636` and
  `ldaps://h:0636` are the same directory. An empty port, as in `ldaps://h:`,
  is the default port.
- A slash after the host is removed.
- The server refuses port 0 and a port above 65535.
- `ldap` and `ldaps` are different. A URL with another port is different.

A host name with one label, for example `dc1`, is resolved through the search
list of the resolver. So `dc1` and `dc1.` are the same directory only when
they resolve to the same host. The IPv4-mapped IPv6 form of an address, for
example `[::ffff:10.0.0.1]`, and the IPv4 form `10.0.0.1` are different
directories.

The server does not translate host names. An internationalized host name
and its punycode form, for example `bücher.example` and
`xn--bcher-kva.example`, count as different directories. Write the host in
the form that you used at the first start.

The server refuses a URL that has user information, a path other than `/`, a
query, a fragment, or a scheme other than `ldap` or `ldaps`. The error does
not show the URL.

If the URL changed by mistake, set `--ldap-url` back to the recorded URL.
If the new directory has other people, use a new `--ldap-provider`. Each
person then gets a new principal with no grant. If the new URL serves the
same people, use the procedure of the next section.

The server also stops at the start when people signed in with the provider ID
before and the database has no recorded URL for it. The record was lost, for
example by a manual change of the database. The same procedure writes it again.
Add the subject attribute that the provider had to the body of the rebind, for
example `"subject":"entryUUID"`. With another attribute, each person gets a new
principal.

The attribute of this rebind is final: a later rebind cannot change it. Find the
correct value in the old configuration before you send the rebind. If a rebind
wrote the wrong attribute, do not set `--ldap-subject` to it. Restore a backup
from before the rebind.

When an administrator made each of these people before their first sign-in, no
principal shows that the ID belongs to a directory. A rebind then answers 409.
It also answers 409 when one of these people came from another kind of provider.
Restore a backup that has the record, or use a new `--ldap-provider`.

The server does the same check at each sign-in, because a restore can change
the record while the server runs. When the restored backup is from before the
provider and has none of its people, the next sign-in writes the record. In
maintenance mode the server cannot write it, so that sign-in fails.

Each such refused sign-in counts as a failure for the lockout, also with the
correct password.

While the record is missing, the server refuses the ID for an OpenID Connect or
OAuth 2.0 provider too. Else that provider would take these people.

## Move to another directory

A rebind gives the provider ID another directory URL. The people keep their
principals, their groups and their grants. Do a rebind only when the subject
attribute of each person has the same value in the new directory. Else a person
gets a new principal, or the principal of another person.

1. Stop each server process. Start it without the `--ldap-*` flags or with the
   old URL. The server does not start with the new URL before the rebind. When
   fresh authentication is on and all administrators sign in through this
   directory, use the old URL. The people of the
   directory cannot sign in during this time.
2. Send the rebind with an access token of a site administrator, or with the
   token of the static administrator:

   ```sh
   curl -X POST https://dustpan.example/api/server/sign-in-providers/corp-ldap/rebind \
     -H "Authorization: Bearer $DUSTPAN_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"url":"ldaps://ldap.new.example","reason":"the directory moved"}'
   ```

3. Start the server with the new `--ldap-url` and the same `--ldap-provider`.
   Until then, a process that still runs with the old URL refuses each sign-in
   of the provider, also of an administrator.

The answer shows what changed:

```json
{
  "id": "corp-ldap",
  "url": "ldaps://ldap.new.example",
  "previousURL": "ldaps://ldap.example.org",
  "subject": "entryUUID",
  "endedSessions": 3,
  "principals": 120,
  "keptMemberships": 45
}
```

`previousURL` is empty when the record was lost. `subject` is the subject
attribute of the provider. `principals` is the number of
principals that sign in through the new directory from now on. `keptMemberships` is
the number of group memberships that sign-ins through the provider gave and that stay,
also the suspended ones.

A kept membership comes from the old directory. It stays until the next sign-in of the
person through the new directory that returns groups. The server then computes the
groups of the person again. If `groups` is `off`, or if the person does not sign in
again, the membership stays. To remove it before that, remove the person from the group.

The rules:

- The caller needs `server:manage-sign-in` and must hold each action that a
  person of the provider holds. This includes the actions of their groups and of
  each group that the provider maps. A disabled person counts too, because an
  administrator can enable the person again. Whoever controls the new directory can
  sign in as each of these people. Else the answer is 403, and the audit entry
  names the missing actions.
- The audit entry of another refused rebind has the error code and the new URL. A URL
  with a user name, a password, a path or a query is not in the entry.
- When fresh authentication is on, the server refuses an access token. Send the
  rebind from a console session with a new sign-in.
- The host of the URL is an IP address or a DNS name of ASCII letters, digits,
  hyphens and underscores. Write an international name in its `xn--` form, here
  and in `--ldap-url`.
- A rebind keeps the subject attribute. The server refuses another one with 409,
  and a lost record with no `subject` in the body with 400.
- The reason is required. The audit entry has the reason, the old URL, the new
  URL and the number of ended sessions.
- The rebind ends each console session of the people of the provider. It does
  not revoke their access tokens, because each token belongs to a principal and
  not to the directory.
- The administrators get the notification `sign-in-provider.rebound`.
- The server refuses an ID of another kind of provider with 409. It also
  refuses an ID with no record when a principal of the ID came from another kind
  of provider, or when no principal came from an LDAP sign-in.
- The server refuses a rebind in maintenance mode.
- The route needs the public URL with HTTPS and a key-encryption key, as each
  route of the sign-in providers does.

## Disabled persons

The disabled rule names an attribute and either a bit mask or a list of
values:

- Active Directory: the attribute `userAccountControl` with the mask `2`.
  The server reads the value as a decimal number. A value that is not a
  number refuses the sign-in. An entry with no value also refuses the
  sign-in, because each entry of Active Directory has this attribute: no
  value can mean that the service account cannot read it.
- 389 Directory Server: the attribute `nsAccountLock` with the value
  `true`. The server compares the values with no case. An entry with no
  value is not disabled.

The project did not test this server with 389 Directory Server.

When the directory reports the person as disabled, the server sends no
password bind. The sign-in service then disables the principal of that
subject. A person that the search does not find gets the same answer as a
wrong password, and the principal stays as it is.

## Groups

The server reads the groups of a person. When a mapping names a group, a
sign-in applies it (see "Mappings"). A group with no mapping changes no
membership.

| Groups | Settings | What the server reads |
| --- | --- | --- |
| `off` | none | No groups. Memberships do not change. |
| `search` | group base DN, group filter, member attribute, group name attribute | The groups below the group base DN whose member attribute holds the DN of the person. |
| `memberOf` | group base DN, memberOf attribute, group name attribute | The memberOf attribute of the person. A group outside the group base DN is not read. |

For example, for `search`: the group filter `(objectClass=groupOfNames)`,
the member attribute `member`, and the name attribute `cn`. For
`memberOf`: the memberOf attribute `memberOf` and the name attribute `cn`.

The server reads nested groups. It searches again for each group that it
found, and returns each group that the person reaches, as one flat list. It
reads each group once, also when the groups make a cycle.

These limits apply:

- At most 1000 groups for one person, nested groups included. More groups
  refuse the sign-in. The server never cuts the list.
- Each group has one name of 1 to 256 bytes of text.

With groups on, a person with no group cannot sign in. An empty answer can
come from a service account that cannot read the groups, and an empty list
would remove each membership of the person. To let a person with no group
sign in, turn groups off, or put each person in a group. In Active
Directory, the primary group of a user, for example `Domain Users`, is not
in `memberOf`.

### Mappings

A mapping names the sign-in provider, one group name from the directory and
one group of OpenDustpan. The server compares the name byte for byte: `Eng`
and `eng` are two names. No route to read or write a mapping exists yet. A
backup holds the mappings. A restore brings them back only for a caller with
the `server:restore-access` action.

With groups on, each sign-in applies the groups of the person to the
memberships that come from this provider:

1. The server adds the person to each group that a mapping names and the
   person does not yet belong to.
2. The server removes the memberships that came from this provider and that
   the groups of the person no longer name.
3. A group name with no mapping changes nothing. The server writes one audit
   entry with the action `group-claim:unmapped-values`.
4. A provider with no mapping at all changes no membership. The server writes
   one audit entry with the action `group-claim:no-mapping`.

The server never adds a person to a closed group. It adds a person to a
protected group only when the group is
[trusted from the identity provider](group-trust-identity-provider.md). A closed
group is a group with `closedToIdentityProvider` on. A protected group
is a group that holds a sensitive action on the installation, or a data role
there with an action that `viewer` and `auditor` do not hold, for example `writer`
([Groups](principals-and-groups.md#groups) has the exact rule). If the server cannot check whether a group is protected, it treats the group as protected.
For each refused group, the server writes one audit entry with the action
`group-claim:refuse-member`, and the sign-in goes on. The memberships that a
person made with the API stay as they are.

A membership from an LDAP sign-in has the source `ldap` and the provider ID.
A mapping of an LDAP provider has the source `ldap` too. A sign-in through
another kind of provider uses the source `claim`, so a mapping of the source
`claim` never applies to an LDAP sign-in.

Each removal counts for the
[mass removal alert](principals-and-groups.md#the-mass-removal-alert) with
the source kind `identity-provider` and the provider ID.

A sign-in fails when the server cannot store the membership changes. No
session starts then.

## Limits

| Limit | Value |
| --- | --- |
| Connection and TLS handshake | 10 seconds |
| One LDAP operation | 10 seconds |
| User name | 256 bytes |
| Password | 1024 bytes |
| Groups of one person | 1000 |
| Read of the groups of one sign-in | 30 seconds |

An error of a sign-in never holds the text of the directory or of the
network. The server writes that text to its log, with the provider ID and
the step that failed.
