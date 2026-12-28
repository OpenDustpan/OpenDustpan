# Host recovery

This guide shows how to recover when every administrator is lost: the host
command makes a temporary administrator for one named person, straight
through the database.

To bring an administrator back step by step, use
[Nobody can sign in](nobody-can-sign-in.md). It starts with this command.

## When to use it

Use the host command after every administrator is lost, for example when
the last site administrator left and no account holds the
site-administrator role.
It needs access to the host that holds the database: that access is the
credential.
It needs no listener, no identity provider and no DNS.

## Before you start

The command runs only when the installation allows host recovery:

- The recovery mode is `bootstrap` (the default) or `signed-request`. Set it
  with `--recovery-mode` or `DUSTPAN_RECOVERY_MODE`. When the mode is `none`,
  the installation has no break-glass: the command refuses, and the operator
  restores from a backup. To use the command, set the mode to `bootstrap`.
  Set `DUSTPAN_RECOVERY_MODE` in the environment of each operator account:
  no store keeps the mode yet.
- `DUSTPAN_DISABLE_HOST_RECOVERY` is not `true` or `1`. See
  [Turn the command off](#turn-the-command-off).
- The database has no pending migration. The command applies no migration:
  on a database with a pending migration it refuses and names the command
  that applies them. Back up the database, start `opendustpan serve
  --database <database>` of the same binary once, then run the command
  again.
- No restore runs. While a restore checks or applies, the command refuses,
  names the restore and writes nothing. Wait until the restore ends, then run
  the command again. A restore that replaces the access tables also replaces
  each temporary administrator that the command made before the restore:
  after such a restore, run the command again.

## Make the temporary administrator

Pass the name of the person and the reason for the recovery. The reason is
at most 500 characters. The name must name no principal that exists.

```sh
opendustpan host create-temp-admin --database sqlite:/var/lib/dustpan/dustpan.db \
  --reason "The last site administrator left the company" alice
```

With no `--reason`, the command asks for the reason on a terminal. With no
terminal and no `--reason`, it refuses.

With SQLite, stop the server first. With PostgreSQL, the server can keep running.

With PostgreSQL, give the command the same TLS settings as the server. When
the server starts with `--tls12-destinations` or `--allow-tls12`, pass the
same flag or set the same variable for the command:

```sh
opendustpan host create-temp-admin --database "$DUSTPAN_DATABASE" \
  --tls12-destinations pg.corp.example:5432 \
  --reason "The last site administrator left the company" alice
```

The command refuses a database URL with `sslmode=prefer`, `sslmode=allow` or
no `sslmode`, as the server does. It also refuses a mode below
`sslmode=verify-full` unless you set `--allow-insecure-database`
(`DUSTPAN_ALLOW_INSECURE_DATABASE`). Give it the same value as the server.
See [TLS versions](../reference/tls.md#postgresql-transport).

The command prints the person, the secret of a new personal access token,
and its fixed expiry:

```text
person: alice
token: <secret>
expires: 2026-10-09T12:00:00Z
```

On standard error it writes a note and the name of the next guide:

```text
note: no break-glass review opens for this temporary administrator yet: review its audit entries by hand after the expiry
next: follow docs/guides/nobody-can-sign-in.md to bring an administrator back
```

The expiry is after the session limit of the installation (setting
`tempadmin.session-limit`, default 1 hour, at most 24 hours), or at the
maximum lifetime of the token policy when that is shorter.

The command reads no token from a configuration file.
It prints the secret once: store it in the secret store of the person.
The person signs in with the console token scheme. Set `SECRET` to the secret
first:

```sh
printf 'Authorization: token %s\n' "$SECRET" | curl -H @- https://dustpan.acme.internal/api/user
```

The answer names the person with `temporaryAdministrator: true` and the
fixed expiry in `expiresAt`, so the console shows a banner for it.
The grant makes the person a site administrator until the expiry.
The access limits and the gates of a site administrator apply to it.
A temporary administrator cannot sign in through the identity provider: it
uses only its token.

A name that a principal already holds is refused: run the command again
with a name that no principal holds.

## What the command writes

The command makes the person, its site-administrator grant, its record and
its token in one transaction. A failure leaves none of them. The create
writes four audit entries in the scope `@server`, with the subject `@host`:

| Action | Object |
| --- | --- |
| `server:manage-principals` | the new person |
| `server:manage-access` | the site-administrator grant on the installation |
| `server:manage-temporary-administrators` | the record, with the reason |
| `server:manage-tokens` | the token of the person |

## What the command may do

A person normally makes only its own tokens, after a sign-in. Recovery has
no sign-in, so the host command has one narrow exception: it issues the
first token of the temporary administrator that the same run makes.
The token ends at the fixed expiry of the record.
The command never issues a second token or a token for another person,
and no API route reaches this exception.

## Turn the command off

Set `DUSTPAN_DISABLE_HOST_RECOVERY=true` (or `1`) in the environment of the
operator account on the host. The command then refuses to run and says so.
`false`, `0` and an empty value keep the command on. The command refuses
any other value, so a typo never turns it on. Unset the variable to use the
command again.

## What the expiry does

At the fixed expiry the server ends all access of the temporary
administrator in one transaction: it disables the principal, ends every
grant that the principal holds and every grant on it, ends every group
membership of the principal and ends its tokens. It keeps the record, so
a later use is still denied.
Each step writes an audit entry in the scope `@server` with the action
`server:manage-temporary-administrators`: the create, each sign-in, and
the expiry.

The expiry also ends the last site administrator. The server does not extend
the time. Before the expiry, make another person a site administrator.

From 30 minutes before the expiry, the server looks each 5 minutes for another
site administrator who can sign in. Each time that it finds none, it writes one warning to its
log and one audit entry in the scope `@server` with the action
`temp-admin:expiry-warning`. A site administrator can read the entry in the
audit log. The first time, the server also records one notification
`site-administrator.last-expiring` in its outbox. The server does not send it:
an installation has no notification destinations yet.

A temporary administrator that ends at the same time or earlier does not count,
and neither does a person whose grant ends by then or has a condition. The check
looks only at the time of the expiry, so a grant that ends a minute later still
counts. A person who cannot sign in does not count either, for example a person
of a disabled identity provider, or a break-glass account with no passkey.
A session limit below 5 minutes can end before the first check. The check can
start later than 5 minutes after the last one when the instance runs a long job.
A check that fails is not tried again before the next one. During maintenance the
check writes the log line and the audit entry, but no notification.

If no site administrator is left, run the host command again.

No break-glass review opens for this temporary administrator yet: review
its audit entries by hand after the expiry. The server writes one warning
to its log when it ends a record with no review. Read the audit entries of
the principal from the create to the expiry, and check the principals, the
grants and the tokens that it made for others: the expiry does not end
those.

The name of an expired temporary administrator stays taken: the principal
stays, disabled. To use the name again, a site administrator deletes the
principal with `DELETE /api/server/principals/{id}`. The delete also deletes
its record.
