# 461. A restore keeps shut off what was shut off

Status: accepted · 2026-12-31. Decided by the project owner (owner, 2026-12-31)

Changes:

- Changes ADR 70 decisions 7 and 24: a credential or a principal that the live data shut off stays off after a restore. The loss of an old passkey does not stop a restore.
- Changes ADR 38 decision 8: a restore of the backup from before a restore does not undo a revocation.
- Changes ADR 389 decision 3: a temporary administrator that ended stays ended after a restore with `server:restore-access`.
- Changes ADR 372 decision 6: the enable of a disabled person needs a fresh
  authentication for everyone, including a temporary administrator, and a
  temporary administrator gets no password-reset exemption.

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

On 31 December 2026 the project owner answered the seven questions of the
proposal. This ADR records the answers and the rules that follow.

## Decision

1. **The line (owner, 2026-12-31).** A credential, a principal or another
   authority that was shut off stays off. The rules (roles, grants, groups and
   members) come from the backup, except the records of decisions 13 to 15. The
   sign-in providers and their settings come from the backup too, but a provider
   that is disabled in the live data stays disabled. A provider that was deleted
   after the backup, or whose trust settings changed materially since the backup,
   is quarantined pending verification: its row comes back inactive, and sign-in
   through it does not work until an administrator verifies it and enables it.
   A trust rule that was deleted after the backup comes back, because it is a
   rule, and the operator chose the rules of the backup. The list of decision 7
   shows it and the quarantined providers.
2. **How the swap applies it (owner, 2026-12-31).** The swap compares the backup
   with the live rows by the stable ID, in its transaction. The live data only
   takes access away, with one exception: the lists and rule sets A1, A2 and A4
   of decision 13. A change that the comparison cannot classify is quarantined
   and listed for repair (decision 13). No option turns this off.
3. **Tokens (owner, 2026-12-31).** A token that is revoked or disabled in the
   live data stays so. A rotation sets an earlier end on the old token and does
   not revoke it, so the earlier end of the two rows applies. The new token is
   not in the backup. So after the restore neither side of the rotated pair
   works, and the operator issues a new token.
4. **Principals (owner, 2026-12-31).** A person or a service principal that is
   disabled in the live data stays disabled. A principal that was deleted after
   the backup comes back disabled, with its grants. An administrator can enable
   it when the delete was the mistake that the restore repairs. A temporary
   administrator that ended is disabled and has no working token by the same
   rules. Its row in `temp_admins` also keeps the live end, so a later enable
   does not give the authority back.
   - With `freshAuthEnabled` on, the enable of a disabled principal
     (`POST /api/server/principals/{id}/enable`) needs a fresh authentication
     for everyone, including a temporary administrator. A disabled break-glass
     account has no exception to this rule. The enable route has no break-glass
     check today, and the build adds it.
   - A temporary administrator makes no password reset code. ADR 372 decision 6
     keeps its two recovery actions: reset the factors of a person and issue an
     enrollment code. The reason, the reach check, the audit entry and the review
     stay. Every other step that needs a fresh authentication refuses a
     temporary administrator with `mfa.fresh-step-required` (ADR 227 decision 6).
5. **Passwords and factors (owner, 2026-12-31).** A password, a passkey or a
   TOTP factor works after the restore only when both sides hold it active.
   - A passkey and a TOTP factor are the same when the ID and the stored key are
     the same. One that is suspended or disabled in the live data stays so.
   - A password is the same when the hash or the set time is the same, because
     the server can renew the hash of an unchanged password. The live hash
     stays, so a changed backup cannot bring its own hash under the same time.
   - A sign-in lockout, a factor lock and their failure counts in the live data
     stay. The backup cannot clear them.
   - A person who loses one of them stays enabled, and signs in with what both
     sides hold: another factor, the password or SSO.
   - A local user who loses the last factor also loses the password. This
     includes a person whose first factor came after the backup. So nobody gets
     a sign-in that is weaker than on one of the two sides. The person is then a
     local user with no password, a state that exists today. A reset code from an
     administrator brings the person back.
   - A person of an LDAP directory who loses the last factor comes back disabled.
     A directory password counts as a fresh authentication when the person has no
     factor and no SSO provider exists. The server cannot take this password away.
     With an SSO provider the password gives no fresh authentication, but the
     rule stays the same there: one rule is simpler, and an operator can delete
     the provider later.
   - An OIDC, SAML or CAS provider checks the factors itself, so nothing changes
     for its persons. A person of a plain OAuth 2.0 provider who loses the last
     factor still signs in, but cannot give a fresh authentication. The
     trusted-header method gets the same rule. No provider can use it yet.
   - No recovery code comes back, as today.
   - The person sees the uniform answer of a failed sign-in. The administrator
     sees the reason in the result and in the audit entry.
6. **Break-glass accounts (owner, 2026-12-31).** The break-glass minimum stays.
   The restore stops, as today, when it lowers the count of working break-glass
   accounts and leaves fewer than two. One loss does not count for this stop:
   the loss of the last passkey through decision 5. Otherwise a rotation of both
   accounts after the backup would block each restore of that backup, with no
   way out. Such an account does not count as a working one afterwards, and
   nobody can rotate it. The operator adds a new account, which needs a fresh
   authentication.
7. **The operator sees it before and after (owner, 2026-12-31).** The check
   before the swap and the result after the swap give these counts, and the
   first 100 entries of each list:
   - The grants and members that come back, and the tokens that stay off.
   - The temporary administrators that stay ended, the runners that stay retired
     and the join tokens that stay used or revoked.
   - The tokens that stop because of a rotation after the backup, each with its
     name and its principal. Each pipeline with such a token needs a new one.
   - The trust rules and the providers that come back or whose settings changed
     since the backup. A trust rule that somebody deleted after a leak is in this
     list. The quarantined providers are in it with their reason.
   - The links from accounts of a Git host to persons that decision 11 leaves out,
     and the links that stay in a restore into an empty installation.
   - The connections to a Git host and the assignments that decision 12 leaves out,
     each with its ID and its namespace.
   - The notification subscriptions that come back suspended, each with its sink and
     the reason. A notice about it can fail, because its own receiver can be
     suspended too.
   - The principals that come back disabled, by reason: disabled in the live
     data, deleted, or the last factor of a directory person lost.
   - The persons who need re-enrollment or cannot sign in until an administrator
     helps, by reason: password changed or factor changed. The list gives the
     count of the active access tokens of each person.
   - The administrators who can still sign in and the usable recovery route. When
     none can, the check says so in plain words, and proves the route of decision
     8. It gives the command `opendustpan host create-temp-admin`, and says that
     the recovery mode `none` must first become `bootstrap`.
   - The active tokens that the backup brought in. A new server knows no
     revocation, so there this count is the only sign.
   - The quarantined records of decisions 13 and 15, the resulting effective
     session and token caps, and the sessions that must sign in again (decision
     14).

   The audit entry has the counts. The result after the swap gives a restricted
   repair list: each quarantined record and each ambiguous change, with the one
   action that repairs it and the permission that the action needs.
8. **The way back in (owner, 2026-12-31).** When no administrator can sign in,
   the operator runs `opendustpan host create-temp-admin`. The first step depends
   on the case:

   | Case | First step of the temporary administrator | Restarts |
   | --- | --- | --- |
   | No provider, no LDAP | Make a new local user and grant the role. The new person makes the reset code for the first administrator | 0, or 2 with `freshAuthEnabled` on |
   | LDAP | Enable one LDAP administrator. This person signs in with the directory password | 0, or 2 with `freshAuthEnabled` on |
   | LDAP, no LDAP administrator is left | Grant the role to a person of the directory, who signs in with the directory password | 0, or 2 with `freshAuthEnabled` on |
   | SSO works, an administrator is disabled | Enable this administrator | 0, or 2 with `freshAuthEnabled` on |
   | SSO works, no administrator is left | Grant the role to a person who signs in through the provider | 0, or 2 with `freshAuthEnabled` on |
   | SSO is broken | Make the provider inactive first. Then do the steps of the first case | 2, or 0 for a stored provider with `freshAuthEnabled` off |
   | Every administrator is disabled | Enable one administrator. When this person lost the password too, do the steps of the first case | 0, or 2 with `freshAuthEnabled` on |

   - The enable is `POST /api/server/principals/{id}/enable`. With
     `freshAuthEnabled` on it needs a fresh authentication for everyone,
     including a temporary administrator (decision 4). A grant needs one too,
     so a temporary administrator gets 403 there. A temporary administrator
     gives no fresh authentication, so the two restarts in the table turn the
     fresh step off for the enable and back on after it.
   - A temporary administrator makes no password reset code. ADR 372 decision 6
     keeps its two recovery actions. To establish a verified administrator from
     a local user, the operator uses the existing host recovery procedure and
     the steps above first.
   - LDAP and SSO turn the sign-in with a local password off. So a new local user
     and a reset code do not help while one of them is on.
   - A wrong disabled rule in the LDAP settings can disable the person again at
     the next sign-in. The operator changes the rule first, with a restart.
   - A provider of the configuration becomes inactive when the operator deletes
     it from the configuration and restarts the server. The API disables a stored
     one. The API answers 409 while `signIn.localPassword.enabled` is `"false"`.
     The operator sets this setting to `null` first. With `freshAuthEnabled` on,
     this change also needs the two restarts.
   - SQLite needs a stop and a start of the server for the command itself. The
     table does not count them.

   A reset of the factors of a person does not help here. By decision 5, the
   person who lost the last factor has no password either, and needs the reset
   code. So the build does not wait for the route of #5905 that resets factors.

   The guide "Nobody can sign in" documents the two-restart path, and it has the
   steps for a person with a local password and for SSO. It does not have the
   LDAP case, the case with disabled administrators and the 409 answer yet. The
   build adds them.
9. **Runners and join tokens follow the line, in each restore (owner,
   2026-12-31).** They are data of a namespace, so also a restore that keeps the
   access tables takes them from the backup. A retired runner stays retired, and
   a join token that was used or revoked stays so. A runner keeps the later of
   its two keys. One that the live data does not hold comes back retired or
   revoked. A restore into an installation that never held a namespace is the
   exception, and its result says how many are active again. #6063 builds this,
   before this ADR.
10. **Notification sinks and subscriptions follow the line, in each restore
    (owner, 2026-12-31).** They are data of a namespace or of the server, and no
    restore keeps the live rows.
    Today the server sends new notifications to the
    address of the backup by itself, also when somebody deleted the sink or changed
    its address. This comes from reading the code, and no test shows it yet.
    - A sink that the live data does not hold comes back, and its subscriptions
      come back suspended. So the server sends nothing to it until a person resumes
      a subscription.
    - A sink whose address or secret differs from the live row is handled the same
      way. This is what the server does today when a person changes the address. A
      person sets the right address and then resumes the subscription.
    - A sink has no switch to disable it. A subscription that is suspended, missing
      or different in the live data comes back suspended. An example is a
      subscription that a person moved to another sink.
    - The deliveries that waited at the time of the backup are skipped, so a fast
      resume sends no old one. A separate change builds this before this ADR.
    - A restore into an installation that never held a namespace is the exception,
      as in decision 9. The subscriptions stay active there, so the alerts work again
      after the loss of a server. The result says how many are active, because a
      test copy of an installation also sends to the real receivers.
11. **Links from accounts of a Git host to persons follow the line (owner,
    2026-12-31).** They are access data, so only a restore that replaces the
    access tables takes them from the backup. A link lets an account of a Git
    host, for example GitHub, run comment commands as the person. The server
    does not mount the routes that make a link yet, so the list is empty today.
    - A link stays only when the live data holds the same link: the same account and
      the same person. A link that a person deleted after the backup does not come
      back. An account that is linked to another person now does not get the old
      person back.
    - The server cannot see whether a person deleted a link or an older restore took
      it away. It leaves the link out in both cases. So the undo of a restore can lose
      links, and the persons make them again.
    - A trust rule comes back, because it is a rule. A link is the credential of one
      person.
    - No link request comes back. The person starts a new one.
    - A link of a person who comes back disabled does not work until an administrator
      enables the person.
    - A link that was made after the backup is not in the backup, so it is gone.
    - A restore into an installation that never held a namespace is the exception,
      as in decision 9. The links stay, and the result gives their count.
12. **Connections to a Git host follow the line, in each restore (owner,
    2026-12-31).** A connection lets the server and the jobs of a namespace use
    the repositories of a GitHub App installation. It is data of the namespace,
    so each restore takes it from the backup. No connection holds a secret, and no request changes its installation
    or its push access: a person can only make it, delete it or make it the default.
    - A connection that the live data does not hold does not come back. A unit that
      names it has no connection until a person makes a new one and sets it.
      When the default connection of the backup does not come back, the namespace has
      no default until a person sets one. Only when no connection is left, the next
      new connection becomes the default by itself.
    - The comparison uses the ID of the connection. When a person deleted a connection
      and made a new one after the backup, for example to take the push access away,
      neither exists after the restore, as with a rotated token in decision 3.
    - The operator assigns each installation to one namespace. The assignment is
      access data, so only a restore that replaces the access tables takes it from the
      backup. An assignment stays only when the live data holds the same one. When the
      operator moved the installation to another namespace after the backup, neither
      namespace has it, and the operator assigns it again.
    - The undo of a restore can lose connections and assignments too, as in decision 11.
    - The result gives the count of each. A restore into an installation that never
      held a namespace is the exception, as in decision 9.
13. **Other records that somebody took away or narrowed follow the line (owner,
    2026-12-31).** Withdrawn access stays withdrawn. These records are data of a
    namespace or of the server, so each restore takes them from the backup today.
    "Tested" means that an end-to-end test shows the harm of today on SQLite and
    PostgreSQL. "Read, not tested" means that it comes from the code only. "Later"
    means that the record exists, but no user can meet the harm in this version.

    | | Record | Harm | With this decision | Proof |
    | --- | --- | --- | --- | --- |
    | A1 | Egress allowlist of the model connection | Later: the connection can reach a private host again that an operator took off the list | The live list stays | Read, not tested |
    | A2 | Proxy rules of jobs, and the private ranges of a runner pool (`allowed_ranges`) | Later: a job can send requests again that somebody stopped | The live rules and ranges stay | Read, not tested |
    | A3 | Collection of a stack or workspace | A person with a grant on the old collection can read or change it again | A restore that keeps the access tables leaves it in its live collection. A restore that replaces them keeps the live collection and quarantines an ambiguous membership for repair | The read is tested |
    | A4 | IP allowlists: of the installation, of a namespace, of a token | An address that somebody shut out can use the API again | The live lists and the live switch stay | Read, not tested |
    | A5 | Output sharing rule | A job of another stack or workspace reads the outputs again | A deleted rule does not come back. A narrowed live rule stays narrow | Tested |
    | A6 | Trigger | The trigger is back and enabled, and a person can fire it. It starts a plan only | A disabled or deleted trigger comes back disabled | Tested |
    | A7 | Release of the registry | A client can install a revoked release again | The later state applies | Tested for a revoked version of a provider |
    | A8 | Key of the registry | The server trusts a deleted key again | A deleted key does not come back. The live bytes of a key win | Read, not tested |

    - **Quarantine ambiguity.** When the comparison cannot tell whether a change
      withdrew or granted access, the restore does not pick one. It quarantines
      the record: the live restriction stays in force, the backup does not widen
      it, and the result puts the record on the restricted repair list with one
      repair action. An administrator with the needed action repairs it.
    - **A1, A2 and A4: the live list stays as it is.** The restore does not compute
      what both sides allow, and it takes nothing from the backup.
      - **The cost: a list that somebody made wider after the backup stays wide.** This
        is so for a hostile change too. "Wider" includes a list that somebody emptied or
        deleted, and a switch that somebody turned off. So these records are the
        exception to decision 2.
      - When the live data does not hold the namespace, the stack, the workspace or the
        pool, the backup decides.
    - **A1 is for later.** No route writes a connection document yet, so the server
      makes no model connection.
    - **A2 is for later.** No runner of this version starts the job proxy.
    - **A3 depends on the grants.**
      - A restore that keeps the access tables keeps the live grants, so the live
        collection is right. When the backup does not hold this collection, the restore
        brings it over from the live data. ADR 51 decision 5 says that a unit with no
        collection cannot exist, and the server refuses each write to one.
      - A restore that replaces the access tables does not join the live collection
        with the grants of the backup. Combining them could give an access that
        neither side gave. When the collection of the backup differs from the live
        collection, the restore quarantines the membership: the unit stays in its
        live collection, the backup grants that would reach it through that
        collection do not apply, and the result lists the unit on the restricted
        repair list. An administrator chooses the collection and the grants.
      - The check and the result count these stacks and workspaces.
      - The reason: a live collection with the grants of the backup could give an access
        that neither side gave. Example: somebody revokes a grant on `team-b`, and then
        moves a workspace into `team-b`. With the live collection and the old grant, the
        person could read the workspace.
      - The restore compares collections by the ID. The backup can hold another
        collection with the name of the live one. The restore never joins the two by
        name, because the grants of one would then cover the units of the other. It
        refuses, or it renames one of them. The OpenSpec change of the build selects
        which.
      - A stack or workspace that goes back to the collection of the backup leaves the
        locks and gates of its live collection. One that stays in its live collection
        keeps them.
    - **A4 has three places.** The switch and the list of the installation and the list
      of each namespace are settings, so this holds in each restore. The list of a token
      is in an access table. In a restore that replaces the access tables, a token that
      both sides hold keeps its live list.
      - With this decision, no restore shuts anybody out with a list.
      - The check before the swap shows the difference in both directions: what the
        live list allows and the backup does not, and the reverse. It compares the
        address ranges, not the text of the entries. This shows a list that somebody
        made wider and that stays wide. An empty list of a namespace lets every address
        pass, so the check shows it as "all addresses".
      - Today the lists of the backup come in. So the check also warns when the two
        lists have no address in common, or when the list of the backup does not hold
        the address of the caller. The warning names the start option
        `--ip-allowlists=false`. This option turns the lists off and keeps them stored.
      - The check shows this before the swap.
    - **A5 has a part for later.** No route takes one output out of a sharing rule
      today. When a route does, such an output does not come back either. A rule
      that the live data narrowed stays narrow. A rule that both sides changed
      differently is quarantined for repair.
    - **A6 becomes worse later.** Today no trigger starts a job by itself. When the
      server starts plans at the times of a schedule, after an apply or on a push, a
      trigger that somebody shut off makes jobs after a restore with no action of a
      person.
    - **A7:** the order is published, deprecated, retracted, revoked. A release moves
      only in this direction, so the later of the two states applies.
    - **A8:** a key has no ID, only its fingerprint. A person can change the stored bytes
      of a key only with a delete and a new registration. So when the two sides hold
      other bytes for one fingerprint, the live bytes stay.
    - **Why a deleted trust rule comes back and a deleted sharing rule does not.** A trust
      rule comes back only in a restore that replaces the access tables. There the
      operator chose the access rules of the backup, and the check lists the rule. It
      gives access only through its service principal, and a principal that somebody
      disabled or deleted stays disabled. A sharing rule comes back in each restore, also
      in one that keeps the live access. It gives the outputs to a job directly, and no
      second rule stops the read.
    - A restore into an installation that never held a namespace is the exception, as
      in decision 9.
14. **The two session and token policies keep the stricter value (owner,
    2026-12-31).** This is only for a restore that replaces the access tables. Both
    are read, not tested.

    | Record | Harm today | With this decision |
    | --- | --- | --- |
    | `access_token_policy` | A longer lifetime or a longer time without use is allowed again | The stricter value of each field applies |
    | `session_policy` | A longer session or an older sign-in for a sensitive change is allowed again | The stricter value of each field applies |

    - A shorter time is stricter. There is one exception: 0 for the time without use of a
      token turns that rule off, so 0 is the least strict value there. In the session
      policy, 0 for the age of a sign-in asks for a new sign-in at each step. So 0 is the
      strictest value there.
    - A switch that disables unused tokens or accounts is stricter when it is on.
    - For the age of a sign-in, the restore compares the effective values. A field with
      no value means the default of 15 minutes.
    - The check before the swap and the result show the resulting effective caps and
      the sessions that must sign in again.
    - A restore into an installation that never held a namespace is the exception, as in
      decision 9. The policies of the backup apply there.
    - Later: when a route can delete the sponsor of an agent (`agent_sponsor`), a deleted
      sponsor does not come back. No route does it today.
15. **A stop that somebody set stays (owner, 2026-12-31).** A freeze, a manual
    lock or a gate that somebody set after the backup stays in force after the
    restore.
    - Harm today, read and not tested: the backup does not hold it, so it is gone. A
      job runs in a freeze, a locked stack or workspace can change, and a change skips
      the gate. Nobody gets a message.
    - This is the reverse of the line: here the restore takes away a stop, and not an
      access. It applies in each restore.
    - A freeze is on a namespace. A manual lock can be on a stack, a workspace, a
      collection or a namespace. A gate can be on each of these or on the installation.
    - When the restored data does not hold the object of a stop, the stop is gone with it.
      A collection that decision 13 brings over keeps its locks and its gates.
    - "Gate" means these rows of `gate_objects`: a gate, an approval rule, an approval
      default, an ownership rule and an access limit. An access limit only takes away what a grant gives, so
      its loss gives access. A session of a break-glass account is outside the access
      limits, so a kept limit cannot stop the last way in.
    - The carry-over of signatures is a value, not a stop. The backup decides it.
    - A kept row can name an approval rule or a set of paths that the backup does not
      hold. The restore brings that row over too.
    - A kept approval rule can name approvers that a restore with the access tables of
      the backup does not hold. Then nobody can approve, and the change stays stopped.
      The result counts these rules.
    - A namespace has at most one active freeze, and an object has at most one manual
      lock. When both sides hold one, the live one stays.
    - When the live policy and the policy of the backup are comparable, the stricter
      one stays in force. When they are incomparable, for example a gate, an
      approval rule, an approval default, an ownership rule or an access limit
      that both sides changed differently, the restore requires review. It keeps
      the live policy in force, quarantines the record, and puts it on the
      restricted repair list. An administrator resolves it.
    - A restore into an installation that never held a namespace is the exception, as in
      decision 9. It has no stop to keep.
16. **Disaster recovery is separate from an online restore (owner,
    2026-12-31).** When the live records are gone entirely, the backup cannot
    establish which access was withdrawn after the backup. The rules of decisions
    1 to 15 apply where live data remains. A restore after a total loss uses a
    separate procedure:
    - Recover into an isolated installation. No normal traffic, external sign-in
      provider, notification sink, runner or Git host connection is active until
      its trust is revalidated.
    - Revalidate trust before reopening: sign-in providers and their issuers,
      keys, TLS and audit signing, Git host connections, runner pools and
      notification sinks. Quarantine each trust record whose continuity is not
      proven.
    - Replace each credential whose continuity cannot be proven. This includes
      access tokens, temporary administrators, passwords and factors, recovery
      codes, join tokens and registry keys. A restored credential does not become
      usable because the live row is gone.
    - Complete an audited reopening checklist. An administrator with the needed
      actions records each check and each decision in the audit log. The
      installation reopens only after the checklist is complete.
    - The combined rules of this ADR must still permit the documented recovery
      when every administrator is disabled. A test proves that path under the
      combined rules, with `freshAuthEnabled` on and off.

For decisions 13 to 15, the check before the swap and the result after it give the
count of each kind. The result also lists the quarantined records on the restricted
repair list.

## Owner decision

The project owner answered the seven questions in proposal order on
2026-12-31:

| Question | Answer | Rules |
| --- | --- | --- |
| 1. Revocation | yes | decisions 1 to 4 and 9 to 12 |
| 2. Passwords and factors | yes | decisions 5 and 6 |
| 3. Re-enable | strict | decisions 4 and 8 |
| 4. Temporary reset codes | no | decisions 4 and 8 |
| 5. Data access | yes | decision 13 |
| 6. Session and token limits | yes | decision 14 |
| 7. Stops | yes | decision 15 |

Answer 3 is strict. With fresh authentication enabled, every enable needs a
fresh authentication, including an enable by a temporary administrator. The
two-restart recovery path of decision 8 applies to everyone.

Answer 4 adds no password-reset exemption for a temporary administrator.
ADR 372 decision 6 keeps its two recovery actions, the reset of the factors of
a person and the issue of an enrollment code. The existing host recovery
procedure establishes a verified administrator first.

If live records are gone entirely, a backup cannot establish later revocations.
Disaster recovery is separate from online restore (decision 16). It requires
isolated recovery, revalidation of trust, credential replacement where
continuity cannot be proven and an audited reopening checklist. A test proves
that the combined rules still permit the documented recovery when every
administrator is disabled.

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
- **An option that turns the line off.** It would repair a hostile or wrong
  shut-off with one restore. But a person who may restore could then bring a leaked
  token back with one flag. This decision does not add one.
- **Treat a total loss as an online restore.** The backup cannot prove what the
  live data withdrew after the backup, so this could revive unknown access.
  Decision 16 separates disaster recovery from an online restore.
- **The allowlists and proxy rules allow only what both sides allow.** A list that
  somebody made wider after the backup would not stay wide. But two lists can have
  nothing in common, and an empty result opens the access in two places:
  - An empty IP allowlist of a namespace means that the namespace has no rule, so each
    address passes.
  - A stack or workspace with no proxy rule gets no job proxy, so its job has no limit.

  An empty IP allowlist of the installation does the reverse: it shuts everybody out.
- **Grants and members follow the line too.** The operator chose the rules of the
  backup. A list shows what comes back.
- **A list of revocations that outlives each restore (#1134).** It is the larger
  step. It also covers a row that the live data no longer holds.

## Consequences

One page of the documentation lists all consequences for the operator. It is the
restore guide, and the check before the restore links to it.

- An access token that both sides hold keeps working for an enabled person, also
  when the person lost the password. The list of decision 7 shows it for each
  person. The password reset has the option `revokeAccessTokens`. The reset of the
  factors is not on `main` yet, and its pull request has the same option.
- With `freshAuthEnabled` on, an enable of a disabled principal needs a fresh
  authentication for everyone, including a temporary administrator. The guide
  "Nobody can sign in" documents the two-restart path.
- The check before the swap gives impact counts and proves a usable recovery
  route. The result after the swap gives the restricted repair list. A
  quarantined provider, an ambiguous collection membership and an incomparable
  policy stay inactive or restricted until an administrator repairs them.
- With #5964, a restore ends every console session. So every person signs in again, and
  a lost password takes effect at once.
- Trust rules come from the backup, also one that somebody deleted after it. The
  list of decision 7 shows it. A sign-in provider that was deleted or whose trust
  settings changed materially comes back quarantined inactive until an
  administrator verifies it.
- When an operator undoes a restore, a runner that joined after the older backup
  comes back retired and must join again.
- **Not covered: the key and the event secret of the GitHub App.** Both come from
  the backup, also after a rotation. A connection of a namespace holds no secret.
  When the operator deleted the old key at GitHub, the operator registers the app
  again.
- A token whose live row is gone, for example after a restore of an older
  backup, comes back. #1134 stays open for this.
- **Condition of the build:** an e2e test goes from "nobody can sign in" to "the
  first administrator signs in with a normal session", with a password and with a
  passkey, when every administrator is disabled. The build does this step before
  the rule of the restore. It proves that the combined rules of decisions 4, 5, 8
  and 16 permit the documented recovery with `freshAuthEnabled` on and off.
- **Later, not in this build:** a reset code by email. Its conditions are: the
  address comes from the backup, and the link comes from the running
  configuration. The server sends no email in maintenance mode. The mailbox alone
  never gives back both the password and the factor.
- The store test for revocations outside the stay, the restore guide, the guide
  "Nobody can sign in", the disaster recovery guide and the specs `mfa` and
  `server-restore` change with the build. The build needs an OpenSpec change,
  with hostile cases for each decision on SQLite and PostgreSQL.
