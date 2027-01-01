# Console sign-in with an OpenID Connect provider

This guide shows how to let persons sign in to the console through one
OpenID Connect provider, for example an identity provider of your company.
The server checks the identity of the person at the provider. Then it
issues its own console session.

## What you need

- The public URL of the server, with HTTPS. Set it with `--public-url`
  (`DUSTPAN_PUBLIC_URL`). The server refuses the sign-in without it.
  The password sign-in of a local user also needs it. Without it, the policy
  shows `enabled: false` with the source `no-public-url`, and the sign-in
  answers 403 with `local-user.public-url-required`.
- A store that keeps console sessions and sign-in providers. The built-in
  SQLite and PostgreSQL stores keep both.

### Why the server has no console sign-in

The capabilities document (`GET /api/dustpan/v1/capabilities`) shows a
signed-in caller the field `consoleSignIn`: `configured` says whether the
installation has a console sign-in, and `condition` names the condition that
decides it.

| `condition` | Console sign-in | What decides it |
| --- | --- | --- |
| `provider` | yes | The configuration names an identity provider. |
| `dev` | yes | The server runs the dev sign-in of `opendustpan dev`. |
| `stored` | yes | The store keeps sessions and sign-in providers, and the public URL is usable. |
| `store-keeps-no-providers` | no | The store of the server keeps no sign-in providers. |
| `store-keeps-no-sessions` | no | The store of the server keeps no console sessions. |
| `no-public-url` | no | The server has no public URL. Set `--public-url`. |
| `public-url-not-usable` | no | The public URL is not `https`, and not `http` on a loopback host. |

The server checks the four causes in the order of the table and shows the
first one that applies. The local-user policy shows the same cause as its
`enabledSource`, and the password routes answer the error code of the cause:
`local-user.store-keeps-no-providers`, `local-user.store-keeps-no-sessions`,
`local-user.public-url-required` or `local-user.public-url-not-usable`.
- A client of the server at the provider: a client ID and a client secret.
- The redirect URI of that client at the provider:
  `<public URL>/api/server/sign-in/<provider ID>/callback`.
- A provider that speaks TLS 1.3. The server connects to the provider with
  TLS 1.3 only. For a provider that speaks only TLS 1.2, start the server with
  `--tls12-destinations <host>:<port>` of the provider, for example
  `idp.corp.example:443`. See [TLS versions](../reference/tls.md).

The provider ID is a name that you choose: 1 to 32 lower-case letters,
digits and hyphens, starting with a letter. For example, `corp`.

## Set the provider

Set the issuer, the provider ID and the client ID with flags or variables.
Set the client secret only in a variable or in a file. A flag shows in
process listings, so the secret has no flag.

```sh
export DUSTPAN_OIDC_CLIENT_SECRET_FILE=/etc/opendustpan/oidc-client-secret
./bin/opendustpan serve \
  --public-url https://dustpan.example \
  --oidc-issuer https://idp.example \
  --oidc-provider corp \
  --oidc-display-name "Example Corp" \
  --oidc-client-id dustpan
```

Only the owner of the secret file can read it. The server refuses a file
that its group or other users can read. Run `chmod 600` on the file.

| Setting | Variable | Default |
| --- | --- | --- |
| `--oidc-issuer` | `DUSTPAN_OIDC_ISSUER` | (none: no sign-in) |
| `--oidc-provider` | `DUSTPAN_OIDC_PROVIDER` | (none) |
| `--oidc-display-name` | `DUSTPAN_OIDC_DISPLAY_NAME` | the provider ID |
| `--oidc-client-id` | `DUSTPAN_OIDC_CLIENT_ID` | (none) |
| `--oidc-scopes` | `DUSTPAN_OIDC_SCOPES` | `profile,email` |
| `--oidc-no-auto-create` | `DUSTPAN_OIDC_NO_AUTO_CREATE` | `false` |
| (no flag) | `DUSTPAN_OIDC_CLIENT_SECRET` | (none) |
| (no flag) | `DUSTPAN_OIDC_CLIENT_SECRET_FILE` | (none) |

The server keeps each space of the client secret. From the file, it ignores
one line ending at the end of the file.

The issuer must use HTTPS. It must have no user information, no query and
no fragment. The server refuses the start with such an issuer, and it does not
change the issuer. The IDs `dev`, `housekeeping`,
`identity-provider`, `local`, `namespace-principal`, `scim-token`, `sign-in`,
`system` and `token` are reserved: the server refuses them for `--oidc-provider` and `--ldap-provider` at start. The server reads the
discovery document of the
provider at the first sign-in, not at start. So the server starts while the
provider is down. When the provider does not answer, the start of a
sign-in answers 502.

### How the server authenticates at the token endpoint

The server sends the client ID and the client secret with the method that the
discovery document of the provider names in
`token_endpoint_auth_methods_supported`:

| Methods in the document | Method of the server |
| --- | --- |
| none, or a list with `client_secret_basic` | `client_secret_basic` |
| a list with `client_secret_post` and without `client_secret_basic` | `client_secret_post` |
| a list with neither | none: the start of a sign-in answers 502 |

For a list with neither, the log line `identity provider not available` names
the methods of the document.

The server sends the code of a sign-in one time. It tries no second method and
follows no redirect of the token endpoint.
Some providers let you choose one method for each client, for example the
setting "Token endpoint authentication method". Choose `client_secret_basic`
there when the document names it. Else the sign-in fails, and the log line
`sign-in refused` holds the status and the error code of the provider, for
example `invalid_client`. The log leaves out an error code that OAuth 2.0 does
not define, because it can hold a secret.

The server follows no redirect of the token endpoint, because the request holds
the code and the client secret. A provider that answers the token request with
a redirect does not work, and the log line holds the status, for example 307.

A provider whose document names no method, but that takes the client secret only
in the body of the request, does not work.

## Set providers through the API

An administrator with a console session that has a recent sign-in can also
add sign-in providers through the API, with no restart. The bootstrap admin
token and other access tokens cannot do this: `POST`, `PATCH` and `DELETE`
answer 403 with `mfa.fresh-step-required` (see "Tokens from a console
session"). The server keeps them in its database. Each provider has its own
ID, issuer and client, so several providers can work side by side. The
examples send the session cookie, the `csrfToken` value of `GET
/api/server/session` and the `Origin` header, as the console does. A write
with the session cookie and no `Origin` header is refused.

Before you add the first provider, make sure that an administrator can still
sign in after it. Beside an identity provider, the server refuses each password
sign-in. So do one of these first:

- [Add a passkey](passkeys.md) to your own local user. This is the short way.
- Create the provider with `"enabled": false`, and follow the steps for an
  installation with no passkey routes, in the rules below.

```sh
curl -X POST https://dustpan.example/api/server/sign-in-providers \
  -H "Cookie: __Host-dustpan_session=$SESSION" \
  -H "Origin: https://dustpan.example" \
  -H "X-Dustpan-CSRF: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"id":"partner","issuer":"https://idp.partner.example","displayName":"Partner",
       "clientID":"dustpan","clientSecret":"...","scopes":["profile","email"]}'
```

| Route | Action |
| --- | --- |
| `GET /api/server/sign-in-providers` | `server:read-tokens` |
| `GET /api/server/sign-in-providers/{id}` | `server:read-tokens` |
| `POST /api/server/sign-in-providers` | `server:manage-sign-in`, and the reach of each person of the ID |
| `PATCH /api/server/sign-in-providers/{id}` | `server:manage-sign-in`, and for some changes the reach of each person |
| `DELETE /api/server/sign-in-providers/{id}` | `server:manage-sign-in` |
| `POST /api/server/sign-in-providers/{id}/rebind` | `server:manage-sign-in`, and the reach of each person of the provider |

The rules:

- The server needs the public URL with HTTPS, and a key-encryption key
  (`DUSTPAN_KEY_ENCRYPTION_KEY`). It encrypts the client secret with that key.
  No answer and no audit entry holds the client secret. An answer has
  `clientSecretSet` only.
- The list also holds the providers of the flags, with the source
  `static`. The API cannot change them: change the flags instead. A static
  provider shows the effective `issuer`, `clientID` and `scopes` of its flags.
  The `issuer` has no user information, query or fragment. The list shows the
  effective issuer of a static provider, because the setting value of
  `oidc-issuer` stays hidden.
- A `PATCH` sends `version`, the version that it read. When the provider
  has another version, the change answers 409. Read the provider again
  and send the change again.
- A change applies at the next sign-in, with no restart.
- Whoever controls an identity provider can sign in as each person of its
  provider ID. So a create needs more than `server:manage-sign-in` when the ID
  has people or mapped groups. You must also hold each action that these people
  and groups hold. A disabled person counts, because a person can enable it
  again. An ID with no people and no mapped group needs
  `server:manage-sign-in` only.
- A site administrator holds each action while
  `access.installationGrantsReachNamespaces` is `true`, the default. With
  `false`, a site administrator holds no action inside a namespace. The change
  then answers 403 when a person of the provider has a role in a namespace.
  See [Grants on the installation and namespaces](roles-and-grants.md#grants-on-the-installation-and-namespaces).
- The rule does not protect a person with no role and no group. A holder of
  `server:manage-sign-in` can create a provider for the ID of such a person and
  sign in as that person.
- The same rule applies to a `PATCH` that can change who signs in. These
  changes are a new `issuer`, `clientID`, `clientSecret`, `scopes`,
  `authorizationURL`, `tokenURL` or `userinfoURL`, a change in `cas`,
  `ldap` or `header`, the correction of a damaged setting, and `enabled` or
  `autoCreate` from `false` to `true`. A change of `displayName` or `claims`,
  and a change of `enabled` or `autoCreate` to `false`, need
  `server:manage-sign-in` only.
- When you do not hold these actions, the answer is 403 and the server stores
  nothing. The audit entry has the outcome `denied` and names the missing
  actions. Ask a person who holds them to make the change, or use the bootstrap
  administrator token.
- A restore changes the providers and their records only when the caller holds
  `server:restore-access`, or when `restore.replace-access-tables` is `true`.
  Any other restore keeps the current ones.
- The issuer must be an `https` URL, with no user name or password, no query
  and no fragment. The server accepts an `http` URL only on a loopback host,
  for tests. The IDs `dev`, `housekeeping`,
  `identity-provider`, `local`, `namespace-principal`, `scim-token`,
  `sign-in`, `system` and `token` are reserved: the server refuses them.
- The server does not read the discovery document of a new provider. The
  first sign-in through a provider with a bad issuer answers 502.
- At a sign-in, the server reads the discovery document from the issuer.
  So only a site administrator may set the issuer: give
  `server:manage-sign-in` to no other person.
- A stored provider can hold an issuer that the server now refuses, for
  example from an older version or a restored backup. The answer shows
  `issuerRefused: true` for it. That provider cannot sign a person in.
  Disable it with `"enabled": false`, which works with any stored value,
  and make a new provider with a new ID for the issuer.
- A stored provider that the server cannot read or that its rules refuse is
  damaged. Only this provider is off. The answer gives the reason in `damage`,
  and names a list that the server cannot read in `unreadable`: `scopes` or
  `header.trustedProxies`. Set the wrong setting again with a `PATCH`, or
  disable or delete the provider.
- A stored LDAP provider can have settings that this version of the server
  cannot read, for example after a restore of another version. The answer
  shows `settingsRefused: true` and no `ldap` field. That provider cannot
  sign a person in, and it does not count as a sign-in path when you turn off
  the password sign-in. Disable it with `"enabled": false`, or restore a backup
  that this version can read.
- Disable a provider with `"enabled": false`. A disabled provider answers
  404 at the start of a sign-in. The disable also ends every active
  session of a person with a subject of the provider, and its audit entry
  holds the count as `sessionsEnded`. A sign-in through the provider that
  is in progress gets no session. The server deletes a provider only
  when no principal has a subject of its ID. Else the delete answers 409 with
  the number of these principals.
  So a provider that the server deletes has no session.
- The server refuses to disable or delete the last enabled identity
  provider while `signIn.localPassword.enabled` is `"false"`. The answer is
  409 with the code `local-user.no-sign-in-path`, the server changes
  nothing, and it writes an audit entry with the outcome `denied`. Else no
  person could sign in. Set `signIn.localPassword.enabled` to `null` first,
  or add another identity provider. When the server
  cannot read the providers or the setting, the change answers 503 with
  `local-user.unavailable` and changes nothing.
- The server gives the same 409 when an enabled
  [damaged provider](trusted-header-sign-in.md#a-damaged-provider) stays and no
  sound one does. The value of `signIn.localPassword.enabled` does not matter
  here. First correct, disable or delete the damaged provider.
- A rebind is for LDAP providers only. See
  [Move to another directory](ldap-sign-in.md#move-to-another-directory).
- The server refuses a change after which no site administrator whose role has
  no end could sign in. Two changes can cause this:
  - You disable the provider of the last site administrator that can sign in.
  - You add or enable a provider while each site administrator signs in with a
    password only. Beside an identity provider, the server refuses each
    password sign-in.

  The answer is 409 with the code `access.last-site-administrator`. The server
  changes nothing and writes an audit entry with the outcome `denied`. First
  add a [passkey](passkeys.md) to a site administrator that is a local user.
  You can also add a break-glass account with a passkey and give it the role.
  Then send the change again.

  An installation can have no passkey routes, for example when the host of its
  public URL is an IP address. Then add the first provider in these steps:
  1. Create the provider with `"enabled": false`.
  2. Create a person with the subject `<provider ID>:<subject at the provider>`
     ([Principals and groups](principals-and-groups.md)).
  3. Give the person the role `site-administrator` with no end.
  4. Enable the provider with `"enabled": true`.

  Check the issuer, the client ID and the client secret before step 4. The
  server cannot check them before the first sign-in.

  The rule applies in maintenance mode too, and maintenance mode refuses a new
  passkey and a new account. Leave maintenance mode first, then do the steps.

  One caller has an exception: a temporary administrator of the host command can
  disable such a provider, and change nothing else of it. The answer then has a
  text in `warnings`, and the audit entry has the reason
  `sign-in-provider.no-administrator-left`. Use it when the provider is broken or
  in wrong hands ([Nobody can sign in](nobody-can-sign-in.md)).
- A change from a console session needs a sign-in inside the token
  freshness window, as a new token does.
- Each create, change or delete of a provider writes an audit entry, and
  then one WARN line `sign-in provider changed` in the server log. The line
  names the provider ID, the kind of the change and the changed settings,
  and never a value. When the server cannot write the audit entry, the
  request answers 500 and the provider stays as it was.

## Plain OAuth 2.0 providers

A provider with no OpenID Connect signs persons in through plain OAuth 2.0.
Such a provider has no discovery document and no ID token. So the server
calls its user-info endpoint with the access token. The `sub` claim of the
answer identifies the person.

The provider must send a `sub` claim that never changes for a person. The
server uses no other claim as the subject, and it has no setting for one. A
name or an email address can move to another person, who would then sign in
as the first one. The user API of GitHub sends `id` and no `sub`, so GitHub
does not work as a plain OAuth 2.0 provider.

Create such a provider through the API with `"mode": "oauth"`. It needs
the authorization URL, the token URL and the user-info URL, and no
issuer:

```sh
curl -X POST https://dustpan.example/api/server/sign-in-providers \
  -H "Cookie: __Host-dustpan_session=$SESSION" \
  -H "Origin: https://dustpan.example" \
  -H "X-Dustpan-CSRF: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"id":"accounts","mode":"oauth","displayName":"Example accounts",
       "clientID":"...","clientSecret":"...","scopes":["profile"],
       "authorizationURL":"https://accounts.example.com/oauth/authorize",
       "tokenURL":"https://accounts.example.com/oauth/token",
       "userinfoURL":"https://accounts.example.com/oauth/userinfo",
       "claims":{"name":"name","username":"login","email":"email"},
       "autoCreate":false}'
```

The rules:

- Each URL must be an `https` URL. The server accepts an `http` URL only
  on a loopback host, for tests.
- `claims` names the claims that give the name of the person that the
  console shows: `name`, `username` and `email`. The defaults are `name`, `preferred_username` and `email`.
  They never identify a person. A request with `claims.subject` answers 400.
- The subject of a person is `<provider ID>:<value of the sub claim>`. The
  value must be a string or a whole number.
- When the answer has no usable `sub` claim, the callback answers 400 with
  `sign-in failed: start the sign-in again`, and no session starts. The
  audit entry of the refusal has the reason `sign-in.subject-missing`.
- `autoCreate` is false when absent: any account at such a provider, for
  example any customer of it, can complete a sign-in. So an administrator
  makes the principal of each person first, with that subject. Set
  `"autoCreate": true` only for a provider whose accounts are all your
  people.
- The server records the user-info URL of each provider ID. A change of it
  answers 409, as a change of the issuer of an OpenID provider does. A change of the mode answers 400.
  Make a new provider ID for another identity provider.
- The server sends a PKCE challenge and a state, as for an OpenID
  provider.
- The server authenticates at the token URL with HTTP Basic
  (`client_secret_basic`). A provider that takes the client secret only in the
  body of the request does not work.

### A fresh sign-in through a plain OAuth 2.0 provider

A plain OAuth 2.0 provider has no `max_age` and no `auth_time`. So the
server cannot make the provider ask the person for a password or a second
factor again, and it cannot read when the person last gave them. A new
sign-in with `fresh=1` proves only that the person has a live session at
the provider.

Thus a sign-in through a plain OAuth 2.0 provider gives no fresh step,
except for the steps that do not read the record of the access cookie yet.
A person of such a provider cannot make a change that needs a fresh step yet:
the change answers 403 with `mfa.fresh-step-required`. A passkey does not help
this person, because only a local user or a break-glass account can sign in
with one. Make the change as a local user with a passkey (see
[Passkeys](passkeys.md)). See "Which sign-in gives a fresh step".

## Keep the provider ID

The server makes the subject of each person from the provider ID and the
subject at the provider: `<provider ID>:<sub>`. For example,
`corp:248289761001`. Never change the provider ID after the first sign-in.
A new ID makes new subjects, so each person gets a new principal with no
grant.

The issuer is not part of the subject. So the server records the issuer
of each provider ID at its first start. A later start that gives a
recorded provider ID another issuer stops before it serves, and the
error names the provider ID and both issuers. In maintenance mode, the
server records nothing. A provider with no recorded issuer then stays
off, and the server starts. A sign-in through it answers 503, and the
list of the sign-in providers shows `"enabled": false` with
`"offReason": "issuer-not-recorded"`. The server records the issuer and
turns the provider on within 10 seconds after the mode ends. If another
instance recorded another issuer first, the provider stays off with the
reason `issuer-changed`: correct the issuer and restart the server. The
server compares the
issuers with a lowercase scheme and host and with no trailing slash, so
`https://IdP.example/` and `https://idp.example` are the same issuer.

The server also checks the issuer at each sign-in, because a restore can
change the record while the server runs. When the restored backup has no
record of the provider, the next sign-in writes it only if no account
with that provider ID has signed in before. Otherwise, the server
refuses the sign-in. Restore a backup with the original record or use
a new provider ID. When the backup has another issuer, the server
refuses each sign-in of the provider until you correct the setting or
restore another backup.

The server also stops at the start when people signed in with the provider ID
before and the database has no recorded issuer for it. The record was lost, for
example by a manual change of the database. No route writes the issuer of such a
provider again. You have two ways back:

- Restore a backup that has the record. Each person keeps the grants of that
  backup.
- Set a new provider ID. Each person then gets a new principal with no grant,
  and an administrator gives the roles again. When no administrator can sign in,
  make a temporary one with [the host command](host-recovery.md).

If the issuer changed by mistake, set `--oidc-issuer` back to the
recorded issuer. Set a new provider ID only when you move to another
identity provider: each person then gets a new principal with no grant.

A principal with the subject `<provider ID>:<sub>` is the principal of
that person, also when an administrator made it as a local principal.

The server never links a person by email address.

## The first sign-in of a person

By default, the first sign-in of a person through an OpenID provider
makes a principal with the source `oidc`, no grant and no group. A plain
OAuth 2.0 provider does so only with `"autoCreate": true`, and the
principal has the source `oauth`. The person can sign in, but can do
nothing until an administrator gives a role. A grant needs a console session
with a recent sign-in (see "Tokens from a console session"). The bootstrap
admin token has no console session, so `POST` on a grant answers 403 with
`mfa.fresh-step-required`. The token can make principals and local users, but
it cannot give them a role. `opendustpan host create-temp-admin` also does not
help: its token is an access token, and it gets the same 403 on a grant. Make
the first administrator with the one-time code of the installation
([Make the first administrator](first-administrator.md)). That administrator
then gives the other roles in a console session.

With `--oidc-no-auto-create`, the server refuses the sign-in of a person
who has no principal yet. It answers 403 and writes an audit entry with
the reason `no principal`. Then an administrator makes each principal
first, with the subject `<provider ID>:<sub>`.

The server always refuses a disabled principal, a break-glass account and
a service principal.

## The sign-in flow

1. The console sends the browser to
   `GET /api/server/sign-in/<provider ID>?return=<path>`. The return path
   must be a path of this server, for example `/console`, of at most 1024
   bytes.
2. The server encrypts the sign-in request into the `__Host-dustpan_signin`
   cookie and sends the browser to the provider. The server stores no
   request. The cookie works for 10 minutes.
3. The provider sends the browser back to the callback. The server deletes
   the cookie, checks the state against it, and checks the ID token. Each
   server sends the code of a callback once. It keeps the used callbacks in
   memory for 10 minutes, and does not share them with the other servers of
   the installation. So the provider must accept each code only once too. If
   it does not, a copy of the callback URL and of the cookie can sign in again
   on another server, or after a restart, until the cookie expires.
4. The server sets the `__Host-dustpan_session` cookie and sends the
   browser to the return path.

Each server exchanges at most 64 codes at once with each provider. A sign-in over
this limit waits up to 3 seconds for a place. Without a place, the answer is `503`
with the code `sign-in.provider-busy`. Start the sign-in again after 5 seconds. The
metric `dustpan_signin_exchange_limit_total` counts these sign-ins. Local users and
break-glass accounts do not use this path, so they can sign in while a provider is
busy.

Both cookies are `Secure` and `HttpOnly`, with the path `/` and no domain.
The `__Host-dustpan_signin` cookie is `SameSite=Lax`, so the browser sends it
when the provider sends the browser back. The `__Host-dustpan_session`
cookie is `SameSite=Strict`.

### Sign in with a passkey

Local users and break-glass accounts do not use a provider. They can sign in
with a passkey and no user name. The console calls
`POST /api/dustpan/v1/sign-in/passkey/begin`, gives the options to the
browser, and sends the result to `POST /api/dustpan/v1/sign-in/passkey/finish`.
The second route sets the same `__Host-dustpan_session` cookie. The steps,
the limits and the reasons for a failure are in
[Sign in with a passkey](passkeys.md#sign-in-with-a-passkey).

## The session

- `GET /api/server/session` answers the session and its CSRF value.
- `POST /api/server/sign-out` ends the session.

The session policy sets the idle limit and the maximum length: 15 minutes
and 12 hours by default. A request with the cookie of a session that ended
only because of one of these limits gets `401` with the code
`session.ended-by-time`. The cookie does not work again. For each
other cause, a cookie that does not sign in gets `401` with the code
`auth.unauthenticated` and one same text, also when the session is past its time
too. Examples are a sign-out, the end of all sessions of the person and an unknown
cookie. The code `mfa.fresh-step-required` does not say that the
session ended. After a restore, the server knows only the
sessions of the backup, with the last use that the backup holds.

A request with the session cookie must send the CSRF value in the
`X-Dustpan-CSRF` header, unless its method is GET, HEAD or OPTIONS. The
server also refuses a request with the cookie from another site. An
`Origin` header must name the public URL or an origin of
`--allowed-origins`.

A console on another origin sends a preflight request. For an origin in
`--allowed-origins`, the server allows the headers `Authorization`,
`Content-Type`, `Dustpan-Channel`, `Idempotency-Key`, `If-Match`, `If-None-Match` and
`X-Dustpan-CSRF`, and the methods GET, POST, PUT, PATCH and DELETE, with
credentials. It caches the answer for 600 seconds. On an answer to a request,
the server sets `Access-Control-Expose-Headers: Retry-After, ETag, Idempotent-Replayed`,
so that the console can read the wait time of a 503 answer, the `ETag` of a profile and
the mark of a replayed answer. A request from another origin gets no CORS headers.

The server answers CORS on `/api/` (including the TFE-compatible API at
`/api/v2/` and the context API at `/api/context/`), and not on
`/tofu/state/`.

Each value of `--allowed-origins` has the form `scheme://host[:port]`. The
scheme is `http` or `https`. The host is in lower case and uses ASCII only
(write an internationalized host in punycode). The value has no default port
(`:443` for `https`, `:80` for `http`), no path, query or fragment, and no
trailing slash. The server refuses to start with the value `null`, the value
`*`, or any other value that does not have this form.

The APIs of the console take the session cookie: the installation API
(`/api/server/`), the tool-neutral API (`/api/dustpan/v1/`), the audit API
(`/api/audit/`) and the API that works with the Pulumi CLI. Each API
applies the same CSRF and origin checks. The TFE-compatible API does not
take the cookie: it answers 401 to a request with the cookie and no token.
A request with an `Authorization` header uses the header and ignores the
cookie. A refused header answers 401, also when the cookie is valid.

The API that works with the Pulumi CLI answers 403 to a console session on
the routes that create and start an update, and on the encrypt and decrypt
routes of the secrets provider. The Pulumi CLI uses these routes with an
access token. A sign-out cannot stop an update, so a session cannot start
one.

## Tokens from a console session

The rules of this section apply when the installation setting
`freshAuthEnabled` is on. Its default is `false`: the server then asks for no
fresh sign-in, and an access token that holds the grant may make a setting
weaker. A token approves a job only when a requirement names its principal. See "The setting freshAuthEnabled" in
[approval rules](approval-rules.md).

A signed-in person can create and rotate access tokens from the console,
on the same routes as with a token. An access token never creates or
rotates a token: the request answers 403 with the error code
`mfa.fresh-step-required`, and changes nothing. The bootstrap admin token is
an access token for this rule, also on every change in the list below. The sign-in of the session
must be fresh: the fresh-authentication window of the session policy sets how old it
can be. The default is 15 minutes. A window of 0 asks for a fresh
authentication at each step, so no sign-in passes. The other values are 60
to 900 seconds.

When the sign-in is older than the window, or the window is 0, a create or
a rotation answers 403 with the field `reauthenticate`, for example
`/api/server/sign-in/corp?fresh=1`. The console sends the browser to that
path, with its own `return` parameter. With `fresh=1`, the server asks the
identity provider for a new authentication (`max_age=0`), and the callback
refuses an authentication that is older. The new session then creates the
token. A plain OAuth 2.0 provider gives no fresh step (see "A fresh sign-in
through a plain OAuth 2.0 provider"). Under a window of 0, each step asks
again, also after a new sign-in.

A session of the password sign-in has no start route. Its `reauthenticate`
field is `/api/dustpan/v1/sign-in/password`: the person signs in again with
the password, through a `POST` to that path. For an LDAP provider, the field is
`/api/dustpan/v1/sign-in/providers/{id}/password`. When the change needs a factor
and the person has none, no new sign-in helps, and the message says how to
enroll a passkey. The answer then has no `reauthenticate` field, except for the
approval or the confirmation of a job, which names the sign-in with a passkey.

For a person with a passkey who did not sign in through OpenID Connect or
CAS, the server can return `/api/dustpan/v1/sign-in/passkey/begin` in
`reauthenticate`. Only a local user or a break-glass account can sign in
with a passkey. For an LDAP, plain OAuth 2.0 or trusted-header account, see
[Which method fits](choose-sign-in.md#which-method-fits).

The same rule holds for these changes:

- the session policy and the sign-in providers
- the token policy
- the roles (`POST` and `PATCH`)
- the grants on the installation, on a namespace, on a collection and on a
  principal (`POST`)
- the members of a group (`POST` and `DELETE`) and the delete of a group,
  because a grant to a group applies to each member
- the approval of a change of the audit chain. Sign in before the server
  restarts with the new setting: maintenance mode refuses a new sign-in
- the IP allowlist of a namespace (`PUT` and `DELETE`)
- the accept of a link from a Git host account to the own principal, because
  the comment commands of that account then run as the principal
- the trust rules and the trust bundles of a namespace (`POST`)
- a setting that can reduce security, for example turning the local password
  sign-in on (see [Settings](settings.md#changes-that-need-a-fresh-sign-in))
- the reveal of a secret value in the console, for a Pulumi stack, for an
  OpenTofu state version and for a profile (`showSecrets=true`)

### Which sign-in gives a fresh step

At each sign-in, the server records how and when the person authenticated
in the access cookie `__Host-dustpan_access`, next to the session cookie.
The fresh step reads that record. It does not read the time of the sign-in
alone. A missing, changed or expired access cookie, or the access cookie of
another session, gives no fresh step. GET `/api/server/session` shows the
record in the fields `freshKind` and `freshAt`.

| Sign-in of the session | Gives a fresh step |
| --- | --- |
| A passkey with user verification | Yes. Only a local user or a break-glass account can sign in with a passkey. |
| A password and a second factor | Yes, for each sign-in method. |
| A new authentication at an OpenID Connect, SAML or CAS provider | Yes. |
| A password alone, local or LDAP | Only for a person with no factor. A configured or enabled identity provider or a policy that requires a factor for all users rules this out. A damaged provider still counts. The policy requires a factor when both `mfa.enabled` and `mfa.requireForAll` are on. |
| A plain OAuth 2.0 provider or the trusted header of a proxy | No. Make the change as a local user with a passkey. |
| A dev sign-in, or a session with a new cookie after a change of a credential | No. |

An agent never does a fresh step.

Some steps read this record only while built-in MFA is on (`mfa.enabled`):
the reveal of a state value through the Pulumi Cloud-compatible API or the
TFE-compatible API, the reveal of a profile value, and a change of an issuer,
a trust rule or a trust rule bundle.
While built-in MFA is off, these steps read only the time of the last sign-in
of the session. Each new sign-in then gives a fresh step, also a password
alone, a plain OAuth 2.0 sign-in with `fresh=1` and a sign-in through the
trusted header.

A person who has no step that counts gets 403 with `mfa.fresh-step-required`
and the message `this change needs a fresh step with a factor, and this
person has no factor`. A local user enrolls a passkey with
`POST /api/dustpan/v1/me/passkeys/register/begin`, then signs in with it.

An access token answers 403 with `mfa.fresh-step-required`. A session with an
old sign-in, and a session under a window of 0, answer 403 with
`reauthenticate` and the same error code. A session with a sign-in time after
the current time is also too old. A session that is not valid at all, for
example one that ended, answers 401 as before. A refused
change adds a failure entry to the audit log.

Set the window with `PATCH /api/server/session-policy` and the field
`freshAuthSeconds` (action `server:manage-sign-in`): 0, or 60 to
900 seconds. A change of the session policy from a console session
also needs a sign-in inside the window, so an old session cannot change
the window.

## Limits of the answer of a provider

The server checks the person that an OpenID provider or a plain OAuth 2.0
provider names before it finds the principal:

- The subject has 1 to 255 bytes and no control character.
- The name, the user name and the email each have at most 256 bytes and
  no control character.
- The `auth_time` claim of an OpenID provider is not more than 1 minute
  after the time of the server. For a sign-in with `fresh=1`, it is not
  more than 1 minute before the start of the sign-in.

The server refuses an answer that breaks a limit. It never cuts a value to
the limit. The audit entry of each refused sign-in records the real reason,
the provider ID and the method kind (`oidc` or `oauth`) in its changes with
the keys `reason`, `provider` and `method`. The reason is one of these:

- `callback does not match the sign-in request`: the sign-in cookie is
  missing, changed or older than 10 minutes, or the state or the provider
  does not match it. A reload of the callback page gives this reason, because
  the first callback deleted the cookie. A restore, the end of all sessions and
  a key ring that the server cannot read give it too. The server log then has
  the line `the sign-in request cookie does not open` with the cause. A forged cookie
  that names an unknown key writes this line too.
- `identity provider answered an error`: the provider sent an error in the
  callback, or its token endpoint refused the code. A copy of
  a used callback gives this reason when another server of the installation
  answered the first one.
- `ID token was refused`: an OpenID Connect provider sent an ID token that
  failed a check. A plain OAuth 2.0 provider has no ID token and never has
  this reason.
- `identity provider answer failed a check`: another answer of the provider
  failed a check, for example the user-info answer of a plain OAuth 2.0
  provider.
- `identity provider is not available`: the provider did not answer, the
  network refused the connection, or all 64 places for a sign-in through this
  provider on this server were in use.
- `sign-in provider is off`: the provider is turned off.
- `sign-in assertion is not valid`: the sign-in method accepted the answer,
  and the second check of the server refused it. The password sign-in of a
  local user has this check and this reason too.
- `sign-in input is not valid`: the callback failed the form check of the
  method.
- `sign-in value was used before`: a one-use value came a second time. A copy
  of a used callback with its cookie gives this reason.
- `sign-in method failed for a reason that the service does not know`: the
  method returned an error of no known class. The sign-in fails closed.
- `no principal`, `principal is disabled`, `principal cannot sign in through
  an identity provider`, `subject is not valid` and `subject over 255
  bytes`: the answer was good, and the server refused the person. These
  refusals answer `403` with the reason.
- `sign-in provider does not match its record`: the database has another
  issuer or directory URL for the provider, for example after a restore or a
  rebind. Or the record is gone and people signed in before. The server log has the
  values and says what to do.
- `sign-in provider changed during the sign-in`: an administrator changed or
  rebound the provider after the sign-in started to use it. The person signs in
  again.
- `assertion names another provider than the route` and `assertion method is
  not the method of the provider`: the method returned a person of another
  provider or of another kind than the provider of the route.

The server log has the rule that failed.

## Audit entries

Each sign-in writes entries with the action `session:sign-in` in the
installation audit log: one for a new principal, and one for the new
session. A refused sign-in writes one entry with the reason, and counts in
the failure limit of its address. A sign-out writes an entry with the
action `session:sign-out`. A change of a credential gives the browser a new
session cookie, with an entry of the action `session:renew`. No entry holds a code, a token, a state or a
cookie value.

A refusal of a client that no credential verified uses a limited room of the
limit on entries. See the [runner API reference](../reference/runner-api.md) for the room.

An entry of a request with the session cookie has the channel `console`,
whatever channel the request declares. Its subject is the subject of the
person, and it has no token ID. In the installation audit log, the entry
also records the ID of the session under the key `sessionId`. The
`session:sign-in` entry of that session names the same ID in its object.
So a token that a console session creates leads back to its sign-in.
