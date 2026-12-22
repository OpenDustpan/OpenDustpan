# Nobody can sign in

This guide brings an administrator back when no administrator can sign in. It
uses a temporary administrator that you make on the host of the server.
[Host recovery](host-recovery.md) explains that command, its limits and what
it writes.

## Find your steps

The fresh step is the setting `freshAuthEnabled`. It is off by default. With the
setting on, an access token cannot change a grant, and a temporary
administrator has only an access token.

| What was lost | Single sign-on | Fresh step | Steps |
| --- | --- | --- | --- |
| The password of each administrator | No provider | Off | 1, 2, 4, 5, 8 |
| The password of each administrator | No provider | On | 1, 2, 3, 4, 5, 8 |
| The passkey of each administrator | No provider | Off | 1, 2, 4, 6, 8 |
| The passkey of each administrator | No provider | On | 1, 2, 3, 4, 6, 8 |
| Each administrator left, or lost the grant | The provider works | Off | 1, 2, 7, 8 |
| Each administrator left, or lost the grant | The provider works | On | 1, 2, 3, 7, 8 |
| The provider does not work | The provider is broken | Off or on | 1, 2, 3, 4, 8 |

Two cases need less:

- A change of the configuration broke the provider: set the earlier value
  again and restart the server. You need no recovery.
- An administrator who lost a passkey and knows the password still signs in with
  the password. With the fresh step off, this person can also change grants.
  Use this guide to get a new passkey.

A break-glass account is faster than this guide. See
[Keep a break-glass account](break-glass-accounts.md).

## 1. Prepare a private directory

You need a shell on the host of the server, `bash`, `curl` and `jq`. The files
of this guide hold secrets, so make them in a directory that only you can
read. Set the public URL of your server, exactly as in `--public-url`. With another
value, each sign-in answers that the password is wrong:

```sh
umask 077
mkdir -p dustpan-recovery
cd dustpan-recovery
export DUSTPAN_URL=https://dustpan.example
```

Define two commands for this shell. `sign_in` asks for a password and keeps the
console session in `admin.cookies`. `api` sends a request with that session.

```sh
sign_in() {
  read -rs -p "Password of $1: " PASSWORD
  export PASSWORD
  jq -n --arg name "$1" '{userName: $name, password: env.PASSWORD}' |
    curl -sS --fail-with-body -c admin.cookies -H "Origin: $DUSTPAN_URL" \
      -H "Content-Type: application/json" -d @- \
      "$DUSTPAN_URL/api/dustpan/v1/sign-in/password"
  unset PASSWORD
  echo "Origin: $DUSTPAN_URL" > admin.header
  curl -sS --fail-with-body -b admin.cookies "$DUSTPAN_URL/api/server/session" |
    jq -r '"X-Dustpan-Csrf: " + .csrfToken' >> admin.header
}

api() {
  curl -sS --fail-with-body -b admin.cookies -c admin.cookies -H @admin.header \
    -H "Content-Type: application/json" "$@"
}
```

## 2. Make the temporary administrator

With SQLite, stop the server first and start it again after the command. When
step 3 applies, start it with the options of step 3. With PostgreSQL, the
server can keep running.

The command needs the database of the server in `DUSTPAN_DATABASE` and, with
PostgreSQL, the TLS settings of the server. The name must name no principal
that exists.

```sh
opendustpan host create-temp-admin \
  --reason "Nobody can sign in" recovery-temp > temp-admin.txt
sed -n 's/^token: /Authorization: Bearer /p' temp-admin.txt > temp-admin.header
sed -n 's/^expires: //p' temp-admin.txt
```

The command prints the end of the temporary administrator, 1 hour from now by
default. Complete the steps before that time, or make another one with
another name.

When the server runs again, read whether the fresh step is on:

```sh
curl -sS --fail-with-body -H @temp-admin.header "$DUSTPAN_URL/api/dustpan/v1/settings" |
  jq '.settings[] | select(.key == "freshAuthEnabled") | {value, source}'
```

## 3. Restart the server with temporary options

Do this step only when the table names it.

- The fresh step is on: start the server with `--fresh-auth-enabled=false`, or
  with `DUSTPAN_FRESH_AUTH_ENABLED=false`.
- The provider is broken: start the server without the flags and variables of
  the provider, for example without `--oidc-issuer` and
  `DUSTPAN_OIDC_ISSUER`. With no provider, the password sign-in is on.
- Both: use both options in one start.

With several instances, stop all of them and start all of them with the same
options.

While the fresh step is off, each access token that holds the permission can
change grants, groups, settings and access tokens with no recent sign-in. A
stolen token of an administrator can do this too. So keep this time short, and
let only your own address reach the server if you can. The server still asks
for a recent sign-in for a password reset, a passkey and a break-glass account.

A provider that an administrator made with the API is not in the
configuration. List the providers:

```sh
curl -sS --fail-with-body -H @temp-admin.header "$DUSTPAN_URL/api/server/sign-in-providers" |
  jq '.providers[] | {id, source, enabled}'
```

Disable each broken provider with the source `api`. Replace `<provider>` with
its ID:

```sh
curl -sS --fail-with-body -H @temp-admin.header "$DUSTPAN_URL/api/server/sign-in-providers/<provider>" |
  jq '{version, enabled: false}' |
  curl -sS --fail-with-body -X PATCH -H @temp-admin.header \
    -H "Content-Type: application/json" -d @- \
    "$DUSTPAN_URL/api/server/sign-in-providers/<provider>" | jq '{id, enabled}'
```

## 4. Make a new administrator with a password

The temporary administrator makes a local user and gives it the role
`site-administrator`:

```sh
curl -sS --fail-with-body -H @temp-admin.header -H "Content-Type: application/json" \
  -d '{"userName":"recovery-admin","displayName":"Recovery administrator","reason":"Nobody can sign in"}' \
  "$DUSTPAN_URL/api/dustpan/v1/local-users" > new-admin.json
jq '{subject: ("principal:" + .principal), role: "site-administrator"}' new-admin.json |
  curl -sS --fail-with-body -H @temp-admin.header -H "Content-Type: application/json" -d @- \
    "$DUSTPAN_URL/api/server/grants" | jq '{id, role}'
```

An answer with `mfa.fresh-step-required` says that the fresh step is on. Do
step 3, then send the second command again.

Choose a password of at least 15 characters. Set it with the set-up code of the
new user:

```sh
read -rs -p "New password: " PASSWORD
export PASSWORD
jq '{oneTimeCode: .setUpCode, password: env.PASSWORD}' new-admin.json |
  curl -sS --fail-with-body -H "Origin: $DUSTPAN_URL" -H "Content-Type: application/json" -d @- \
    "$DUSTPAN_URL/api/dustpan/v1/local-users/redeem"
unset PASSWORD
```

Sign in, and read the grants as proof that the new administrator works:

```sh
sign_in recovery-admin
api "$DUSTPAN_URL/api/server/grants" | jq '.grants | length'
```

An answer with `local-user.password-sign-in-off` or
`local-user.second-factor-required` says that a provider is on. Use step 7
when the provider works, and step 3 when it does not.

When the provider is broken, stop here and repair the provider with this
administrator. The password sign-in of this administrator ends when the
provider is on again. The administrators of the provider then sign in as
before. Continue with step 8.

## 5. Give an administrator the password back

Find the principal ID of the person:

```sh
api "$DUSTPAN_URL/api/server/principals" | jq '.principals[] | {id, displayName}'
```

Make a reset code. Replace `<principal ID>`. The reset ends every session of
the person. Set `revokeAccessTokens` to `true` when somebody else may know the
password, and issue new tokens later:

```sh
api -d '{"principal":"<principal ID>","reason":"Nobody can sign in","revokeAccessTokens":false}' \
  "$DUSTPAN_URL/api/dustpan/v1/local-users/reset" > reset.json
```

Give the code in `reset.json` to the person on another channel. The person sets
a new password with it. See [Local users](local-users.md). In this shell, the
commands are:

```sh
read -rs -p "New password: " PASSWORD
export PASSWORD
jq '{oneTimeCode: .resetCode, password: env.PASSWORD}' reset.json |
  curl -sS --fail-with-body -H "Origin: $DUSTPAN_URL" -H "Content-Type: application/json" -d @- \
    "$DUSTPAN_URL/api/dustpan/v1/local-users/redeem"
unset PASSWORD
```

The person signs in and reads the grants. Replace `<user name>`:

```sh
sign_in <user name>
api "$DUSTPAN_URL/api/server/grants" | jq '.grants | length'
```

## 6. Replace an account with a lost passkey

No route deletes the lost passkey of another person. A password reset keeps
the passkey, so the old account can sign in but cannot do a step that
needs a recent sign-in, and it cannot add a new passkey.

The person keeps the new account of step 4 as the own account and adds a passkey
to it ([Passkeys](passkeys.md)). To use another user name, change the name in the
commands of step 4. The new account holds no grant and no group of the old
account, so give it what the person needs.

Then delete the old account. Its access tokens and grants end with it. Replace
`<principal ID>` with the ID of the old account:

```sh
api -X DELETE "$DUSTPAN_URL/api/server/principals/<principal ID>"
```

Do not delete the account of step 4 in step 8.

## 7. Give the role to a person of the provider

The person signs in once through the provider. The server then knows the
person, also when the person has no permission. Find the principal ID:

```sh
curl -sS --fail-with-body -H @temp-admin.header "$DUSTPAN_URL/api/server/principals" |
  jq '.principals[] | {id, subject, displayName}'
```

Check the subject with the person before you continue. Replace `<principal ID>`:

```sh
curl -sS --fail-with-body -H @temp-admin.header -H "Content-Type: application/json" \
  -d '{"subject":"principal:<principal ID>","role":"site-administrator"}' \
  "$DUSTPAN_URL/api/server/grants" | jq '{id, role}'
```

The person loads the console again and is an administrator.

## 8. Clean up

Do each part. The commands use the temporary administrator, which ends itself
last. When it ended already, a site administrator sends the same requests.

When you did step 3, start the server again with its usual options: without
`--fresh-auth-enabled=false` and with the repaired provider. Check that the
fresh step has the value that it had before:

```sh
curl -sS --fail-with-body -H @temp-admin.header "$DUSTPAN_URL/api/dustpan/v1/settings" |
  jq '.settings[] | select(.key == "freshAuthEnabled") | {value, source}'
```

Delete the new user of step 4, unless you keep the account on purpose. Check
first that another administrator can sign in:

```sh
curl -sS --fail-with-body -X DELETE -H @temp-admin.header \
  "$DUSTPAN_URL/api/server/principals/$(jq -r .principal new-admin.json)"
```

Read the audit log:

```sh
curl -sS --fail-with-body -H @temp-admin.header \
  "$DUSTPAN_URL/api/audit/entries?organization=@server" |
  jq -r '.entries[] | [(.atMs / 1000 | floor | todate), .subject, .action, .object, .outcome] | @tsv'
```

The newest entry is first. Expect these entries, and look for others that no
person can explain. The token of the temporary administrator has the subject
`recovery-temp`:

| Subject | Action | Step |
| --- | --- | --- |
| `@host` | `server:manage-principals`, `server:manage-access`, `server:manage-temporary-administrators`, `server:manage-tokens` | 2: the command makes the person, the grant, the record and the token |
| `recovery-temp` | `server:manage-temporary-administrators` | One entry for each request with the token |
| An ID that starts with `ins-` | `server:manage-settings` | A start of the server with other options |
| `recovery-temp` | `local-user.created` (two entries), `password.reset-created` | 4: the new user and its set-up code |
| `recovery-temp` | `server:manage-access` | 4 and 7: the grant of `site-administrator` |
| The new user | `password.reset-used`, `session:generation-bumped`, `session:sign-in` | 4: the password and the sign-in |
| The new user | `password.reset-created`, `session:generation-bumped` | 5: the reset code |
| The person | `password.reset-used`, `session:generation-bumped`, `session:sign-in` | 5: the new password and the sign-in |
| The new user, or `recovery-temp` | `server:manage-principals` | 6 and 8: the deletion of an account |

The expiry and the deletion of the temporary administrator do not end a grant, a
user or a token that it made for others. So check each `server:manage-access`
entry of `recovery-temp`.

End the temporary administrator and delete the files:

```sh
TEMP_ADMIN=$(curl -sS --fail-with-body -H @temp-admin.header "$DUSTPAN_URL/api/server/principals" |
  jq -r '.principals[] | select(.subject == "recovery-temp") | .id')
curl -sS --fail-with-body -X DELETE -H @temp-admin.header \
  "$DUSTPAN_URL/api/server/principals/$TEMP_ADMIN"
cd ..
rm -r dustpan-recovery
```

Keep two administrators who can sign in, and
[a break-glass account](break-glass-accounts.md), so that you do not need this
guide again.
