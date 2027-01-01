# Nobody can sign in

This guide brings an administrator back when no administrator can sign in. It
uses a temporary administrator that you make on the host of the server.
[Host recovery](host-recovery.md) explains that command, its limits and what
it writes.

This page needs no right in OpenDustpan. The right that it uses is a shell on
the host with access to the database of the server. Each person who has that can
become an administrator, so protect both.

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

You need a shell on the host of the server, `bash`, `curl` and `jq`. When your
shell is not `bash`, start `bash` first. The files of this guide hold secrets, so
make them in a directory that only you can read. Set the public URL of your
server, exactly as in `--public-url`. With another value, each sign-in answers
that the password is wrong:

```sh
umask 077
mkdir -p dustpan-recovery
cd dustpan-recovery
export SERVER=https://dustpan.example
```

Define these commands for this shell. Paste the whole block:

```sh
# request sends a request. It shows a refusal of the server as an error.
request() {
  local answer
  if answer=$(curl -sS --fail-with-body "$@"); then
    [ -z "$answer" ] || printf '%s\n' "$answer"
  else
    printf '%s\n' "$answer" >&2
    return 1
  fi
}

# temp_api sends a request as the temporary administrator.
temp_api() {
  request -H @temp-admin.header -H "Content-Type: application/json" "$@"
}

# api sends a request with the session of the last sign_in.
api() {
  request -b admin.cookies -c admin.cookies -H @admin.header \
    -H "Content-Type: application/json" "$@"
}

# new_password <file> sets a password with the code in the file.
new_password() (
  read -rs -p "New password: " PASSWORD; echo
  read -rs -p "The same password again: " AGAIN; echo
  if [ "$PASSWORD" != "$AGAIN" ]; then
    echo "The two passwords are not the same. Nothing changed." >&2
    exit 1
  fi
  export PASSWORD
  jq '{oneTimeCode: (.setUpCode // .resetCode), password: env.PASSWORD}' "$1" |
    request -H "Origin: $SERVER" -H "Content-Type: application/json" -d @- \
      "$SERVER/api/dustpan/v1/local-users/redeem" || exit 1
  echo "The password is set."
)

# sign_in <user name> starts a session and reads the grants as proof.
sign_in() (
  rm -f admin.cookies admin.header
  read -rs -p "Password of $1: " PASSWORD; echo
  export PASSWORD
  jq -n --arg name "$1" '{userName: $name, password: env.PASSWORD}' |
    request -c admin.cookies -H "Origin: $SERVER" \
      -H "Content-Type: application/json" -d @- \
      "$SERVER/api/dustpan/v1/sign-in/password" || exit 1
  CSRF=$(request -b admin.cookies "$SERVER/api/server/session" | jq -er .csrfToken) || exit 1
  printf '%s\n' "Origin: $SERVER" "X-Dustpan-Csrf: $CSRF" > admin.header
  GRANTS=$(api "$SERVER/api/server/grants" | jq -e '.grants | length') || exit 1
  echo "$1 is signed in and sees $GRANTS grants."
)
```

A command that asks for a value stands alone in its block. Do not paste more
lines with it, because the shell can take the next line as the value.

## 2. Make the temporary administrator

The command needs the database of the server. Type or paste its URL at the
prompt, so that no password is in the history of the shell. For SQLite, use an
absolute path, for example `sqlite:/var/lib/dustpan/dustpan.db`:

```sh
read -rs -p "Database URL: " DUSTPAN_DATABASE; export DUSTPAN_DATABASE
```

With PostgreSQL, the command also needs the TLS settings of the server, and the
server can keep running. With SQLite, stop the server first. The name
`recovery-temp` must name no principal that exists.

```sh
opendustpan host create-temp-admin \
  --reason "Nobody can sign in" recovery-temp > temp-admin.txt
sed -n 's/^token: /Authorization: Bearer /p' temp-admin.txt > temp-admin.header
sed -n 's/^expires: /The temporary administrator ends at /p' temp-admin.txt
```

By default, the temporary administrator ends after 1 hour. Complete the steps
before that time, or make another one. Then use its name in place of
`recovery-temp` in step 8 too.

With SQLite, start the server again with its usual options. Then read whether
the fresh step is on, and keep the answer for step 8:

```sh
temp_api "$SERVER/api/dustpan/v1/settings" |
  jq '.settings[] | select(.key == "freshAuthEnabled") | {value, source}' |
  tee fresh-step-before.json
```

When the server cannot start with its usual options, do step 3 first. The answer
then shows the temporary value. Read the usual value in the configuration of the
server, and write it down.

## 3. Restart the server with temporary options

Do this step only when the table names it.

- The fresh step is on: start the server with `--fresh-auth-enabled=false`, or
  with `DUSTPAN_FRESH_AUTH_ENABLED=false`.
- The provider is broken: start the server without each option of the provider.
  For OpenID Connect, these are the flags that start with `--oidc-` and the
  variables that start with `DUSTPAN_OIDC_`. For LDAP, they start with `--ldap-`
  and `DUSTPAN_LDAP_`. A configuration file can hold them too. Keep a copy of
  them for step 8. With no provider, the password sign-in is on.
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
temp_api "$SERVER/api/server/sign-in-providers" |
  jq '.providers[] | {id, source, enabled}'
```

Disable each broken provider with the source `api`. Replace `<provider>` with
its ID, and write the ID down, because step 8 enables the provider again:

```sh
temp_api "$SERVER/api/server/sign-in-providers/<provider>" |
  jq '{version, enabled: false}' |
  temp_api -X PATCH -d @- "$SERVER/api/server/sign-in-providers/<provider>" |
  jq '{id, enabled, warnings}'
```

The warning `no site administrator whose role has no end can sign in now` is
expected: no administrator is left until you finish step 4. Do step 4 before the
temporary administrator ends.

Only the temporary administrator can disable the provider of the last
administrator. Each other caller, also the bootstrap admin token, gets the error
`access.last-site-administrator`. The server can still refuse the temporary
administrator with one of these errors:

- `mfa.fresh-step-required`: the fresh step is on. Turn it off first, as this
  step says.
- `local-user.no-sign-in-path`: the setting `signIn.localPassword.enabled` is
  `"false"`, and this is the last provider. Step 4 needs the password sign-in.
  Turn it on with the command below, then disable the provider.

```sh
REVISION=$(temp_api "$SERVER/api/dustpan/v1/settings" | jq -r .revision)
request -X PATCH -H @temp-admin.header -H "If-Match: \"$REVISION\"" \
  -H "Content-Type: application/merge-patch+json" \
  -H "Idempotency-Key: password-sign-in-$(date +%s)" \
  -d '{"signIn.localPassword.enabled":"true"}' \
  "$SERVER/api/dustpan/v1/settings" |
  jq '.settings[] | select(.key == "signIn.localPassword.enabled") | {value, source}'
```

The error `settings.locked` says that the configuration of the server sets the
value. Delete that option, and restart the server.

When the provider is on again at the end, set the value back to `"false"`.

The password sign-in stays off while an enabled
[damaged provider](trusted-header-sign-in.md#a-damaged-provider) is there. In the
list of the providers, its `damage` is not empty. Disable it too before step 4.

In maintenance mode, the host command and the disable of a provider work. The
change of the setting does not: it gets the error `maintenance.in-maintenance`.

### A provider in wrong hands

Use this order when an attacker controls the provider of your administrators. The
attacker can hold sessions and access tokens of these people.

1. Let only your own address reach the server, for example with a rule in the
   firewall or in the proxy. This stops the attacker at once, and it protects the
   time while the fresh step is off.
2. If the server is in maintenance mode, stay in it. The mode refuses each new
   sign-in and each new token.
3. Do steps 1 and 2 of this page. If the fresh step is on, turn it off as above.
4. List the providers. Disable the provider of the attacker with the command
   above, and each other provider that nobody can explain. The server ends each
   session of their people in the same step. It does not end their access tokens.
   A provider with another source than `api` is in the configuration: restart the
   server without its options, as this step says. This restart ends no session, so
   go on with item 5 at once.
   The error `local-user.no-sign-in-path` in maintenance mode needs one more
   step. Check that the rule of item 1 works, and leave the mode with the last
   command after this list. Then turn the password sign-in on, and disable the
   provider at once.
5. At once, disable each person of the provider that you do not trust, with the
   first two commands after this list. The disable stops the access tokens and
   the grants of the person. After an error 403, send the same request with the
   bootstrap admin token: your temporary administrator does not hold each right
   of the person.
6. If the server is in maintenance mode, leave it now, with the last command
   after this list.
7. Do step 4 of this page. Then add a passkey to the new administrator, or
   [make a break-glass account](break-glass-accounts.md).
8. The disable of a person does not end what the person made for others. Read
   the lists of the local users, the tokens, the grants, the trust rules, the
   group claims, the providers and the settings. Delete or change each entry that
   nobody can explain. Then read the audit log as in step 8, also the pages with
   older entries, because an attacker can fill the first page. The
   [audit log guide](audit-log.md) shows how to read the next page.
9. Do step 8. Do not enable the provider again until its owner has it back.
   Delete the rule of item 1 last.

List the people of the provider:

```sh
temp_api "$SERVER/api/server/principals?prefix=<provider>:&limit=1000" |
  jq '.principals[] | {id, subject, displayName, disabledAt}'
```

Disable one person. Replace `<principal ID>`:

```sh
temp_api -X POST "$SERVER/api/server/principals/<principal ID>/disable" |
  jq '{id, subject, disabledAt}'
```

Leave maintenance mode:

```sh
temp_api -X POST "$SERVER/api/dustpan/v1/maintenance/leave" | jq '{state}'
```

## 4. Make a new administrator with a password

The temporary administrator makes a local user:

```sh
temp_api -d '{"userName":"recovery-admin","displayName":"Recovery administrator","reason":"Nobody can sign in"}' \
  "$SERVER/api/dustpan/v1/local-users" > new-admin.json
jq '{principal, subject}' new-admin.json
```

It gives the user the role `site-administrator`:

```sh
jq '{subject: ("principal:" + .principal), role: "site-administrator"}' new-admin.json |
  temp_api -d @- "$SERVER/api/server/grants" | jq '{id, role}'
```

An error with `mfa.fresh-step-required` says that the fresh step is on, and the
user has no role yet. Do step 3, then send this last command again.

Choose a password of at least 15 characters. It must not hold the user name or
a word of the name of the person, here `recovery` or `administrator`. It must not
hold the word `dustpan`. The command asks for the password two times:

```sh
new_password new-admin.json
```

After an error with a code that starts with `password.`, run the command again
with another password. The code in the file stays valid. The error
`local-user.password-sign-in-off` says that a provider is on. When the provider
is broken, do step 3 and then run `new_password` again. Then sign in:

```sh
sign_in recovery-admin
```

Expect a number of grants above 0. Here, the errors
`local-user.password-sign-in-off` and `local-user.second-factor-required` say
that a provider is on. Use step 7 when the provider
works. Use step 3 when it does not.

When the provider is broken, stop here and repair the provider with this
administrator. The password sign-in of this administrator ends when the
provider is on again. The administrators of the provider then sign in as
before. Continue with step 8.

## 5. Give an administrator the password back

Find the principal ID of the person:

```sh
api "$SERVER/api/server/principals?kind=person&limit=1000" | jq '.principals[] | {id, displayName}'
```

Make a reset code. Replace `<principal ID>`. The reset ends every session of
the person. Set `revokeAccessTokens` to `true` when somebody else may know the
password, and issue new tokens later:

```sh
api -d '{"principal":"<principal ID>","reason":"Nobody can sign in","revokeAccessTokens":false}' \
  "$SERVER/api/dustpan/v1/local-users/reset" > reset.json
```

Give the code in `reset.json` to the person on another channel. The person sets
a new password with it. See [Local users](local-users.md). In this shell, the
command is:

```sh
new_password reset.json
```

The rules of step 4 apply, with the user name and the name of this
person. After an error with a code that starts with `password.`, run the command
again with another password.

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
api -X DELETE "$SERVER/api/server/principals/<principal ID>"
```

Do not delete the account of step 4 in step 8.

## 7. Give the role to a person of the provider

The person signs in once through the provider. The server then knows the
person, also when the person has no permission. Find the principal ID:

```sh
temp_api "$SERVER/api/server/principals?kind=person&limit=1000" |
  jq '.principals[] | {id, subject, displayName}'
```

Check the subject with the person before you continue. Replace `<principal ID>`:

```sh
temp_api -d '{"subject":"principal:<principal ID>","role":"site-administrator"}' \
  "$SERVER/api/server/grants" | jq '{id, role}'
```

The person loads the console again and is an administrator. An error with
`mfa.fresh-step-required` says that the fresh step is on: do step 3, then send
the last command again.

## 8. Clean up

Do each part in this order. The first two parts prove that an administrator can
sign in under the usual options. Until then, delete nothing: the temporary
administrator and the new user of step 4 are your only way in.

### Put the usual options back

When you disabled a provider with the API in step 3, repair it and enable it
again. Do this before the restart, while the fresh step is off:

```sh
temp_api "$SERVER/api/server/sign-in-providers/<provider>" |
  jq '{version, enabled: true}' |
  temp_api -X PATCH -d @- "$SERVER/api/server/sign-in-providers/<provider>" |
  jq '{id, enabled}'
```

The answer can be 403 because the people of the provider hold actions that you
do not hold. This occurs when `access.installationGrantsReachNamespaces` is
`false` and a person of the provider has a role in a namespace. Use the
bootstrap administrator token for this command, or set the value to `true`
until the provider is enabled. See
[Grants on the installation and namespaces](roles-and-grants.md#grants-on-the-installation-and-namespaces).

The error `access.last-site-administrator` says that no person of the provider
is a site administrator. The provider would then lock out the new administrator.
[Create a person of the provider and give it the role](console-sign-in.md#set-providers-through-the-api)
first.

When you restarted the server in step 3, start it again with its usual options:
without `--fresh-auth-enabled=false`, and with each option of the repaired
provider. Then compare the fresh step with the answer of step 2:

```sh
temp_api "$SERVER/api/dustpan/v1/settings" |
  jq '.settings[] | select(.key == "freshAuthEnabled") | {value, source}' |
  diff fresh-step-before.json - && echo "The fresh step is as before."
```

### Prove that an administrator can sign in

The administrator who stays signs in now. This is the person of step 5 or 7, the
new user when you did step 6, or an administrator of the repaired provider. With a
password in this shell, replace `<user name>`:

```sh
sign_in <user name>
```

Expect a number of grants above 0. Another person, or a person of the provider,
signs in with the browser. The person then opens the path `/api/server/grants`
of the public URL in the same browser. Expect a list of grants, not an error.

Else stop here. Do not delete the new user or the temporary administrator. Go
back to the step that failed.

An answer `401` to `temp_api` says that the temporary administrator ended
already. The session of `sign_in` can then send its requests:

```sh
TEMP_ENDED=yes
temp_api() { api "$@"; }
```

This can be the session of the new user. So after this command, do "Delete the
new user" last, and skip "Sign out". The block of that part refuses until the
temporary administrator is deleted.

When `api` answers `401` too, the administrator who stays does the rest in the
console: read the audit log, and delete `recovery-temp` and the new user. When
both deletions passed, delete the files of the token, and go on with the last
block of this guide:

```sh
rm temp-admin.txt temp-admin.header && touch new-user.done
```

### Delete the new user

Delete the new user of step 4. When this account is the administrator who stays,
skip this block:

```sh
rm -f new-user.done && touch new-user.delete
if [ -n "$TEMP_ENDED" ] && [ -e temp-admin.header ]; then
  echo "Delete the temporary administrator first." >&2
else
  temp_api -X DELETE "$SERVER/api/server/principals/$(jq -r .principal new-admin.json)" &&
    touch new-user.done && echo "The new user is deleted."
fi
```

The error `access.last-site-administrator` says that no other person is a site
administrator. Keep the new user and this directory. Do step 7 for the person who
stays, while your requests still work. Then prove the sign-in again, and send the
block again.

Only when the new user is the administrator who stays, keep this account. The
command does nothing after the block above:

```sh
if [ -e new-user.delete ]; then
  echo "You sent the deletion of the new user, so this command does nothing." >&2
else
  touch new-user.done && echo "The new user stays."
fi
```

When you sent the deletion by mistake and it failed, send
`rm new-user.delete` first.

### Read the audit log

```sh
temp_api "$SERVER/api/audit/entries?organization=@server&pageSize=200" |
  jq -r '.entries[] | [(.atMs / 1000 | floor | todate), .subject, .action, .object, .outcome] | @tsv'
```

The newest entry is first. Expect these entries, and look for others that no
person can explain. A local user shows as `local:lus-` and an ID. For the new
user of step 4, the field `subject` in `new-admin.json` holds this value:

| Subject | Action | Step |
| --- | --- | --- |
| `@host` | `server:manage-principals`, `server:manage-access`, `server:manage-temporary-administrators`, `server:manage-tokens` | 2: the command makes the person, the grant, the record and the token |
| `recovery-temp` | `server:manage-temporary-administrators` | Each request with the token of the temporary administrator |
| `ins-` and an ID | `server:manage-settings` | Each start of the server |
| `recovery-temp` | `server:manage-sign-in` | 3 and 8: a provider of the API goes off and on |
| `recovery-temp` | `server:manage-settings` | 3: the password sign-in goes on |
| `recovery-temp` | `local-user.created` (two entries), `password.reset-created` | 4: the new user and its set-up code |
| `recovery-temp` | `server:manage-access` | 4 and 7: the grant of `site-administrator`. The outcome `failure` is a grant that the fresh step refused |
| `local:lus-` and an ID | `password.reset-used`, `session:generation-bumped`, `session:sign-in` | 4, 5 and 8: a new password and a sign-in |
| `local:lus-` and an ID | `password.reset-refused` | 4 and 5: a password that a rule refused |
| A person of the provider | `session:sign-in` | 7 and 8: a sign-in with the browser |
| `sign-in:local` | `sign-in.password-failed` | A sign-in with a wrong password, also before this guide |
| `sign-in:local` | `password.reset-refused` | 4 and 5: a second use of a code. The object is `local-user:unknown` |
| `local:lus-` and an ID | `password.reset-created` | 5: the reset code |
| `local:lus-` and an ID, or `recovery-temp` | `server:manage-principals` | 3: the disable of a person of the provider. 6 and 8: the deletion of an account |

A subject that starts with `housekeeping:` is a sweep of the server, not a person.

The expiry and the deletion of the temporary administrator do not end a grant, a
user or a token that it made for others. So check each `server:manage-access`
entry of `recovery-temp`.

### Delete the temporary administrator

```sh
TEMP_ADMIN=$(temp_api "$SERVER/api/server/principals?prefix=recovery-temp" |
  jq -r '.principals[] | select(.subject == "recovery-temp") | .id')
if [ -n "$TEMP_ADMIN" ] && temp_api -X DELETE "$SERVER/api/server/principals/$TEMP_ADMIN"; then
  rm temp-admin.txt temp-admin.header
  echo "The temporary administrator is deleted."
else
  echo "The temporary administrator is NOT deleted. Keep the files." >&2
fi
```

After an error, keep this directory: it holds the only copy of the token. Check
that the server runs, then send the block again. After the error
`access.last-site-administrator`, do step 7 or step 4 first, before the temporary
administrator ends.

This deletion comes after the log that you read. So read the newest entries once
more as the administrator who stays. When this person used `sign_in` in this
shell, send the command here. Else open the audit log in the console:

```sh
api "$SERVER/api/audit/entries?organization=@server&pageSize=10" |
  jq -r '.entries[] | [(.atMs / 1000 | floor | todate), .subject, .action, .object, .outcome] | @tsv'
```

Expect `server:manage-principals` with the ID of the temporary administrator.

### Sign out and delete the files

When the administrator who stays used `sign_in` in this shell, end this session:

```sh
api -X POST "$SERVER/api/server/sign-out" && echo "The session ended."
```

Delete the files. The command does this only when the temporary administrator
is deleted, and when you deleted or kept the new user:

```sh
if [ -e temp-admin.header ]; then
  echo "The temporary administrator still exists. Delete it first." >&2
elif [ -e new-admin.json ] && [ ! -e new-user.done ]; then
  echo "The new user of step 4 still exists. Delete it or keep it first." >&2
else
  cd .. && rm -r dustpan-recovery && unset DUSTPAN_DATABASE
fi
```

Keep two administrators who can sign in, and
[a break-glass account](break-glass-accounts.md), so that you do not need this
guide again.
