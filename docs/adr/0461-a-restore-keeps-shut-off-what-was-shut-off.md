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
   rules (roles, grants, groups and members) come from the backup.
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
   - A person who loses the password or the last factor in this way comes back
     disabled. This includes a person whose first factor came after the backup.
     So nobody gets a sign-in that is weaker than on one of the two sides.
   - No recovery code comes back, as today.
6. **Break-glass accounts.** The restore stops, as today, when it lowers the
   count of working break-glass accounts and leaves fewer than two. The loss of
   the last passkey through decision 5 alone does not stop it. Otherwise a
   rotation of both accounts after the backup would block each restore of that
   backup, with no way out. In recovery mode `none`, `host create-temp-admin`
   refuses, so this loss stops the restore too. The check says it before the
   restore and names the way out: change the recovery mode.
7. **The operator sees it before and after.** The check before the restore and
   the result give these counts, and the first 100 entries of each list:
   - The grants and members that come back, and the tokens that stay off.
   - The principals that come back disabled, by reason: disabled in the live
     data, deleted, password changed, factor changed.
   - The enabled administrators that stay. When none stays, the text says so and
     gives the next command.
   - The active tokens that the backup brought in. A new server knows no
     revocation, so there this count is the only sign.

   The audit entry has the counts.
8. **The way back in.** The operator restores, runs
   `opendustpan host create-temp-admin`, resets and enables one administrator,
   and that person does the rest. The guide gives these steps, also for an
   attacker who disabled everybody.

## Questions to the owner

1. **Does a temporary administrator that ended stay ended?** ADR 389 decision 3,
   in an ADR that the owner decided, says that a restore with
   `server:restore-access` "still takes `temp_admins` from the backup".
   Recommendation: yes, the live end applies to the row of the backup.
   - Gain: a backup from the 24 hours of a temporary administrator does not give
     the authority back.
   - Loss: the restored rows are not an exact copy of the backup, and ADR 389
     decision 3 gets a condition.
2. **Do decisions 5 and 6 apply?** They narrow ADR 70 decision 24 ("a restore
   included"). They also touch ADR 306 decision 3 (owner), which refuses a change
   that leaves no enabled break-glass principal. Recommendation: yes.
   - Gain: an attacker who set a password or a passkey is out after the restore,
     and an old password that leaked does not work again.
   - Loss: each person who changed the password, replaced the only factor or
     added a first factor after the backup needs an administrator after each
     such restore. The installation can be without a break-glass account until
     somebody adds one.

   An installation that signs in only through SSO has no local password, so the
   password rule touches nobody there. The factor rule touches only a person
   who has a passkey or a TOTP factor in OpenDustpan.

## Alternatives

- **The backup decides everything, as today.** The operator must find and repeat
  each revocation by hand.
- **The live password and factors stay.** Nobody needs a reset. But the password
  that an attacker set then stays on an enabled account with the grants of the
  backup. That is worse than today.
- **The live passkeys stay for break-glass accounts only.** An attacker with
  `server:manage-principals` could have rotated them, and would stay in.
- **Grants and members follow the line too.** The operator chose the rules of the
  backup. A list shows what comes back.
- **A list of revocations that outlives each restore (#1134).** It is the larger
  step. It also covers a row that the live data no longer holds.

## Consequences

- A token whose live row is gone, for example after a restore of an older
  backup, comes back. #1134 stays open for this.
- **Condition of the build:** an e2e test proves decision 8. After an attack, a
  restore brings all people back disabled. `host create-temp-admin` runs, the
  temporary administrator resets and enables one administrator, and that person
  enables the others. Nobody proved yet that a temporary administrator can do
  this.
- The store test for revocations outside the stay, the restore guide and the
  specs `mfa` and `server-restore` change with the build. The build needs an
  OpenSpec change, with hostile cases for each decision on SQLite and
  PostgreSQL.
