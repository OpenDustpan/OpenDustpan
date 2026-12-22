# 461. A restore keeps shut off what was shut off

Status: proposed · 2026-12-22. The project owner did not decide it yet

Changes:

- Changes ADR 70 decision 7: a credential or a principal that the live data shut off stays off after the restore.
- Changes ADR 38 decision 8: a restore of the backup from before a restore does not undo a revocation.

## Context

ADR 70 decision 7 lets a holder of `server:restore-access` replace the access
tables. The tokens and the principals then come from the backup. The swap
applies again only the revocations of the current stay in maintenance mode. So
a token that a person revoked in normal operation after the backup works again,
and a disabled person is enabled again. The restore guide says so, and a store
test expects it. A leaked token is the bad case.

A part of the rule exists. A backup holds no recovery code, and a lock or a
disable of a TOTP factor carries over to the person. ADR 218 decision 4 (owner)
keeps the current principals and tokens in a restore of one namespace.

The operator who replaces the access tables wants the roles and the grants of
the backup. This ADR separates the two.

## Decision

1. **The line.** A credential or a principal that was shut off stays off. The
   rules (roles, grants, groups and members) come from the backup.
2. **How the swap applies it.** The swap compares the backup with the live rows
   by the stable ID, in its transaction. The live data only takes access away.
   Decision 5 is the one exception. No option turns this off.
3. **Tokens.** A token that is revoked or disabled in the live data stays so. A
   rotation sets an earlier end on the old token and does not revoke it, so the
   earlier end of the two rows applies.
4. **Principals.** A person or a service principal that is disabled in the live
   data stays disabled. A principal that was deleted after the backup comes back
   disabled, with its grants. So it has no access, and an administrator can
   enable it when the delete was the mistake that the restore repairs.
5. **Passwords and second factors.** For a person that both sides hold, the
   password, the passkeys and the TOTP factor come from the live data. So an
   old password, an old passkey and a used recovery code stay off. A rule
   that only took factors away would leave a person who replaced a factor with
   none, and that sign-in is weaker than on both sides. When the restored keys
   cannot open a live factor, the person comes back disabled.
6. **The last break-glass account.** There is no exception. The swap applies
   decisions 3 to 5 before it counts the working break-glass accounts. The
   restore stops, as today, when it lowers the count and leaves fewer than two.
   The operator then enables an account that the backup holds and restores
   again. The replay of a stay keeps its own exception.
7. **The operator sees it.** The check before the restore and the result give
   the count and the first 100 entries of each list: the grants and members
   that come back, the tokens that stay off, and the principals that stay
   disabled. The audit entry has the counts. The result also has the count of
   the active tokens that the backup brought in. On a new server this is the
   only sign, because that server knows no revocation. The guide says to review
   them.
8. **An attacker disabled everybody.** The operator restores, runs
   `opendustpan host create-temp-admin`, and enables each person that the result
   names. The guide gives these steps for this case.

## Question to the owner

**Does a temporary administrator that ended stay ended?** ADR 389 decision 3
(the owner decided that ADR) says: "The path with the access tables does not
change. A restore by a caller with `server:restore-access` still takes
`temp_admins` from the backup."

Recommendation: yes, ended stays ended. The rows still come from the backup, and
a row that ended in the live data gets that end.

- Gain: a backup from the 24 hours of a temporary administrator does not give
  the authority back. An open row with a past end time does not make the next
  sweep disable a person whom somebody enabled again.
- Loss: ADR 389 decision 3 is then no longer true without a condition. The
  restored rows are not an exact copy of the backup.

Without this answer, decision 4 still keeps the principal disabled, when nobody
enabled it again. If the owner says yes, this ADR also changes ADR 389
decision 3.

## Alternatives

- **The backup decides everything, as today.** The operator must find and repeat
  each revocation by hand.
- **Grants and members follow the line too.** The operator chose the rules of the
  backup. A list shows what comes back.
- **A deleted principal stays deleted.** It is as safe, but a restore could then
  not repair a wrong delete.
- **A list of revocations that outlives each restore (#1134).** It is the larger
  step. It also covers a row that the live data no longer holds.

## Consequences

- A factor or a password that an attacker set in the live data stays too. An
  administrator resets the person. The guide says so.
- A token whose live row is gone, for example after a restore of an older
  backup, comes back. #1134 stays open for this.
- The store test for revocations outside the stay, the restore guide and the
  specs `mfa` and `server-restore` change with the build.
- The build needs an OpenSpec change. It has hostile cases for each decision on
  SQLite and PostgreSQL.
