# 461. A restore keeps shut off what was shut off

Status: proposed · 2026-12-22. The project owner did not decide it yet

Changes:

- Changes ADR 70 decisions 7 and 24: a credential or a principal that the live data shut off stays off after a restore. The loss of an old passkey does not stop a restore.
- Changes ADR 38 decision 8: a restore of the backup from before a restore does not undo a revocation.

## Context

ADR 70 decision 7 lets a holder of `server:restore-access` replace the access
tables. The tokens and the principals then come from the backup. The swap
applies again only the revocations of the current stay in maintenance mode. So
a token that a person revoked in normal operation after the backup works again,
and a disabled person is enabled again. The restore guide says so, and a store
test expects it.

A part of the rule exists. No recovery code comes back, and a lock or a disable
of a TOTP factor carries over to the person. ADR 218 decision 4 (owner) keeps
the current principals and tokens in a restore of one namespace.

A person does such a restore after an attack, for example. The operator wants
the roles and the grants of the backup, not the leaked token.

## Decision

1. **The line.** A credential or a principal that was shut off stays off. The
   rules (roles, grants, groups and members) come from the backup. The sign-in
   providers and their settings come from the backup too, but a provider that is
   disabled in the live data stays disabled. The result lists each enabled
   provider whose settings changed since the backup.
2. **How the swap applies it.** The swap compares the backup with the live rows
   by the stable ID, in its transaction. The live data only takes access away.
   No option turns this off.
3. **Tokens.** A token that is revoked or disabled in the live data stays so. A
   rotation sets an earlier end on the old token and does not revoke it, so the
   earlier end of the two rows applies.
4. **Principals.** A person or a service principal that is disabled in the live
   data stays disabled. A principal that was deleted after the backup comes back
   disabled, with its grants. An administrator can enable it when the delete was
   the mistake that the restore repairs.
5. **Passwords and factors.** A password, a passkey or a TOTP factor works after
   the restore only when both sides hold it.
   - A passkey and a TOTP factor are the same when the ID and the stored key are
     the same. One that is suspended or disabled in the live data stays so.
   - A password is the same when the hash or the set time is the same, because
     the server can renew the hash of an unchanged password. The live hash
     stays, so a changed backup cannot bring its own hash under the same time.
   - A person who loses one of them stays enabled, and signs in with what both
     sides hold: another factor, the password or SSO.
   - A local user who loses the last factor also loses the password. This
     includes a person whose first factor came after the backup. So nobody gets
     a sign-in that is weaker than on one of the two sides. The person is then a
     local user with no password, a state that exists today. A reset code from an
     administrator brings the person back.
   - A person of an LDAP directory who loses the last factor comes back disabled,
     because the server cannot take the directory password away.
   - An OIDC, SAML or CAS provider checks the factors itself, so nothing changes
     for its persons. A person of an OAuth or trusted-header provider who loses
     the last factor still signs in, but cannot give a fresh authentication.
   - No recovery code comes back, as today.
   - The person sees the uniform answer of a failed sign-in. The administrator
     sees the reason in the result and in the audit entry.
6. **Break-glass accounts.** The restore stops, as today, when it lowers the
   count of working break-glass accounts and leaves fewer than two. One loss does
   not count for this stop: the loss of the last passkey through decision 5.
   Otherwise a rotation of both accounts after the backup would block each
   restore of that backup, with no way out. Such an account does not count as a
   working one afterwards, and nobody can rotate it. The operator adds a new
   account, which needs a fresh authentication.
7. **The operator sees it before and after.** The check before the restore and
   the result give these counts, and the first 100 entries of each list:
   - The grants and members that come back, and the tokens that stay off.
   - The principals that come back disabled, by reason: disabled in the live
     data, deleted, or the last factor of a directory person lost.
   - The persons who cannot sign in until an administrator helps, by reason:
     password changed or factor changed. The list gives the count of the active
     access tokens of each person.
   - The administrators who can still sign in. When none can, the check says so in
     plain words. It gives the command `opendustpan host create-temp-admin`, and
     says that the recovery mode `none` must first become `bootstrap`.
   - The active tokens that the backup brought in. A new server knows no
     revocation, so there this count is the only sign.

   The audit entry has the counts.
8. **The way back in is the way of today.** When no administrator can sign in,
   the operator runs `opendustpan host create-temp-admin`.
   - An administrator who lost only the factor: the temporary administrator resets
     the factors, as ADR 372 decision 6 allows. The person signs in with the
     password and adds a new passkey.
   - An administrator who lost the password: the temporary administrator cannot
     make a reset code. It makes a new local user and grants the role. The new
     person signs in and makes the reset code. The guide "Nobody can sign in"
     has these steps. With `freshAuthEnabled` on, they need one more start of the
     server.

## Questions to the owner

1. **Does a temporary administrator that ended stay ended?** ADR 389 decision 3,
   in an ADR that the owner decided, says that a restore with
   `server:restore-access` "still takes `temp_admins` from the backup".
   Recommendation: yes, the live end applies to the row of the backup.
   - Gain: a backup from the 24 hours of a temporary administrator does not give
     the authority back.
   - Loss: the restored rows are not an exact copy of the backup, and ADR 389
     decision 3 gets a condition.
2. **Do decisions 5 and 6 apply, and may a temporary administrator make a password
   reset code after a recovery?** Recommendation: yes to both. The answer changes
   three decisions:
   - ADR 70 decision 24, "a restore included": the loss of an old passkey does not
     stop a restore.
   - ADR 306 decision 3 (owner): it refuses a change that leaves no enabled
     break-glass principal. After such a restore, no break-glass account may work.
   - ADR 372 decision 6 (owner): it allows "exactly two steps" with no fresh
     authentication. The password reset code would be the third step. The reason,
     the reach check, the audit entry and the review stay.

   What it gives and costs:
   - Gain of decisions 5 and 6: an attacker who set a password or a passkey is out
     after the restore, and an old password that leaked does not work again.
   - Loss: each person who changed the password, replaced the only factor or added
     a first factor after the backup needs an administrator after each such
     restore. The installation can be without a break-glass account until somebody
     adds one.
   - Gain of the reset code: decision 8 becomes one step. The temporary
     administrator gives the first administrator a reset code. Without it, the
     operator makes a new local user, grants the role, signs in as this user and
     deletes the user at the end. With `freshAuthEnabled` on, the operator also
     restarts the server two times.
   - Loss: a stolen token of a temporary administrator can take over an account
     within its reach. The step adds little for an attacker. The person who runs
     the host command already owns the host and the database. The token ends after
     1 hour by default and after 24 hours at the latest. It can already grant the
     role to a new user while `freshAuthEnabled` is off, which is the default.

   Decisions 5 and 6 also work with the way of today. The two halves can get
   different answers.

   An installation that signs in only through SSO has no local password, so the
   password rule touches nobody there. The factor rule touches only a person
   who has a passkey or a TOTP factor in OpenDustpan.

## Alternatives

- **The backup decides everything, as today.** The operator must find and repeat
  each revocation by hand.
- **The live password and factors stay.** This was the first version of this ADR.
  Nobody needs a reset. But the password that an attacker set then stays on an
  enabled account with the grants of the backup. That is worse than today.
- **Each person who loses a credential comes back disabled.** An administrator then
  makes two steps for each person, and SSO stops for a person who lost only a
  passkey. The password state "no password" gives the same protection.
- **The live passkeys stay for break-glass accounts only.** An attacker with
  `server:manage-principals` could have rotated them, and would stay in.
- **The recovery mode `none` stops the restore.** The server does not know the mode
  of the host, so it cannot make this check.
- **Grants and members follow the line too.** The operator chose the rules of the
  backup. A list shows what comes back.
- **A list of revocations that outlives each restore (#1134).** It is the larger
  step. It also covers a row that the live data no longer holds.

## Consequences

One page of the documentation lists all consequences for the operator. It is the
restore guide, and the check before the restore links to it.

- An access token that both sides hold keeps working for an enabled person, also
  when the person lost the password. The list of decision 7 shows it for each
  person. The two resets have the option `revokeAccessTokens`.
- A token whose live row is gone, for example after a restore of an older
  backup, comes back. #1134 stays open for this.
- **Condition of the build:** an e2e test goes from "nobody can sign in" to "the
  first administrator signs in with a normal session", with a password and with a
  passkey. The build does this step before the rule of the restore.
- **Later, not in this build:** a reset code by email. Its conditions are: the
  address comes from the backup, and the link comes from the running
  configuration. The server sends no email in maintenance mode. The mailbox alone
  never gives back both the password and the factor.
- The store test for revocations outside the stay, the restore guide and the
  specs `mfa` and `server-restore` change with the build. The build needs an
  OpenSpec change, with hostile cases for each decision on SQLite and
  PostgreSQL.
