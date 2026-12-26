# 461. A restore keeps shut off what was shut off

Status: proposed · 2026-12-22. The project owner did not decide it yet

Changes:

- Changes ADR 70 decisions 7 and 24: a credential or a principal that the live data shut off stays off after a restore. The loss of an old passkey does not stop a restore.
- Changes ADR 38 decision 8: a restore of the backup from before a restore does not undo a revocation.

After a yes, the answers change two more ADRs. Question 1 changes ADR 389 decision 3, and questions 3 and 4 change ADR 372 decision 6.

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
   rules (roles, grants, groups and members) come from the backup, except the records
   of decisions 13 to 15. The sign-in
   providers and their settings come from the backup too, but a provider that is
   disabled in the live data stays disabled. A provider or a trust rule that was
   deleted after the backup comes back, because it is a rule, and the operator chose
   the rules of the backup. The list of decision 7 shows it.
2. **How the swap applies it.** The swap compares the backup with the live rows
   by the stable ID, in its transaction. The live data only takes access away, with
   one exception: the lists and rule sets A1, A2 and A4 of decision 13.
   No option turns this off.
3. **Tokens.** A token that is revoked or disabled in the live data stays so. A
   rotation sets an earlier end on the old token and does not revoke it, so the
   earlier end of the two rows applies. The new token is not in the backup. So
   after the restore neither of the two works, and the operator makes a new token.
4. **Principals.** A person or a service principal that is disabled in the live
   data stays disabled. A principal that was deleted after the backup comes back
   disabled, with its grants. An administrator can enable it when the delete was
   the mistake that the restore repairs. A temporary administrator that ended is
   disabled and has no working token by the same rules. Its row in `temp_admins`
   also keeps the live end, so a later enable does not give the authority back.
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
   - The tokens that stop because of a rotation after the backup, each with its
     name and its principal. Each pipeline with such a token needs a new one.
   - The trust rules and the providers that come back or whose settings changed
     since the backup. A trust rule that somebody deleted after a leak is in this
     list.
   - The links from accounts of a Git host to persons that decision 11 leaves out,
     and the links that stay in a restore into an empty installation.
   - The connections to a Git host and the assignments that decision 12 leaves out,
     each with its ID and its namespace.
   - The notification subscriptions that come back suspended, each with its sink and
     the reason. A notice about it can fail, because its own receiver can be
     suspended too.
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
8. **The way back in.** When no administrator can sign in, the operator runs
   `opendustpan host create-temp-admin`. The first step depends on the case:

   | Case | First step of the temporary administrator | Restarts |
   | --- | --- | --- |
   | No provider, no LDAP | Make a new local user and grant the role. The new person makes the reset code for the first administrator | 0, or 2 with `freshAuthEnabled` on |
   | LDAP | Enable one LDAP administrator. This person signs in with the directory password | 0 |
   | LDAP, no LDAP administrator is left | Grant the role to a person of the directory, who signs in with the directory password | 0, or 2 with `freshAuthEnabled` on |
   | SSO works, an administrator is disabled | Enable this administrator | 0 |
   | SSO works, no administrator is left | Grant the role to a person who signs in through the provider | 0, or 2 with `freshAuthEnabled` on |
   | SSO is broken | Make the provider inactive first. Then do the steps of the first case | 2, or 0 for a stored provider with `freshAuthEnabled` off |
   | Every administrator is disabled | Enable one administrator. When this person lost the password too, do the steps of the first case | 0, or 2 with `freshAuthEnabled` on |

   - The enable is `POST /api/server/principals/{id}/enable`. It needs no fresh
     authentication today, so an access token can do it with `freshAuthEnabled` on.
     A grant does need one, so it answers 403 there. Question 3 asks to change this
     and keeps the restarts of the table.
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

   The guide "Nobody can sign in" has the steps for a person with a local
   password and for SSO. It does not have the LDAP case, the case with disabled
   administrators and the 409 answer yet. The build adds them.
9. **Runners and join tokens follow the line, in each restore.** They are data of a
   namespace, so also a restore that keeps the access tables takes them from the
   backup. A retired runner stays retired, and a join token that was used or
   revoked stays so. A runner keeps the later of its two keys. One that the live
   data does not hold comes back retired or revoked. A restore into an
   installation that never held a namespace is the exception, and its result says
   how many are active again. #6063 builds this, before this ADR.
10. **Notification sinks and subscriptions follow the line, in each restore.** They
    are data of a namespace or of the server, and no restore keeps the live rows.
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
11. **Links from accounts of a Git host to persons follow the line.** They are
    access data, so only a restore that replaces the access tables takes them from
    the backup. A link lets an account of a Git host, for example GitHub, run comment
    commands as the person. The server does not mount the routes that make a link
    yet, so the list is empty today.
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
12. **Connections to a Git host follow the line, in each restore.** A connection lets
    the server and the jobs of a namespace use the repositories of a GitHub App
    installation. It is data of the namespace, so each restore takes it from the
    backup. No connection holds a secret, and no request changes its installation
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
13. **Other records that somebody took away or narrowed follow the line.** They are
    data of a namespace or of the server, so each restore takes them from the backup
    today. "Tested" means that an end-to-end test shows the harm of today on SQLite and
    PostgreSQL. "Read, not tested" means that it comes from the code only. "Later"
    means that the record exists, but no user can meet the harm in this version.

    | | Record | Harm | With this decision | Proof |
    | --- | --- | --- | --- | --- |
    | A1 | Egress allowlist of the model connection | Later: the connection can reach a private host again that an operator took off the list | The live list stays | Read, not tested |
    | A2 | Proxy rules of jobs, and the private ranges of a runner pool (`allowed_ranges`) | Later: a job can send requests again that somebody stopped | The live rules and ranges stay | Read, not tested |
    | A3 | Collection of a stack or workspace | A person with a grant on the old collection can read or change it again | A restore that keeps the access tables leaves it in its live collection. A restore that replaces them puts it into the collection of the backup | The read is tested |
    | A4 | IP allowlists: of the installation, of a namespace, of a token | An address that somebody shut out can use the API again | The live lists and the live switch stay | Read, not tested |
    | A5 | Output sharing rule | A job of another stack or workspace reads the outputs again | A deleted rule does not come back | Tested |
    | A6 | Trigger | The trigger is back and enabled, and a person can fire it. It starts a plan only | A disabled or deleted trigger comes back disabled | Tested |
    | A7 | Release of the registry | A client can install a revoked release again | The later state applies | Tested for a revoked version of a provider |
    | A8 | Key of the registry | The server trusts a deleted key again | A deleted key does not come back. The live bytes of a key win | Read, not tested |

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
      - A restore that replaces the access tables does not keep the live collection. The
        stack or workspace goes back to the collection of the backup, with the grants of
        the backup. So a person with a grant on the old collection can read or change it
        again. The check and the result count these stacks and workspaces.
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
        locks and gates of its live collection.
    - **A4 has three places.** The switch and the list of the installation and the list
      of each namespace are settings, so this holds in each restore. The list of a token
      is in an access table. In a restore that replaces the access tables, a token that
      both sides hold keeps its live list.
      - After a yes, no restore shuts anybody out with a list.
      - The check before the restore shows the difference in both directions: what the
        live list allows and the backup does not, and the reverse. It compares the
        address ranges, not the text of the entries. After a yes, this shows a list that
        somebody made wider and that stays wide. An empty list of a namespace lets every
        address pass, so the check shows it as "all addresses".
      - Today the lists of the backup come in. So the check also warns when the two
        lists have no address in common, or when the list of the backup does not hold
        the address of the caller. The warning names the start option
        `--ip-allowlists=false`. This option turns the lists off and keeps them stored.
      - The check does not wait for the answer.
    - **A5 has a part for later.** No route takes one output out of a sharing rule
      today. When a route does, such an output does not come back either.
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
14. **The two session and token policies keep the stricter value.** This is only for a
    restore that replaces the access tables. Both are read, not tested.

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
    - A restore into an installation that never held a namespace is the exception, as in
      decision 9. The policies of the backup apply there.
    - Later: when a route can delete the sponsor of an agent (`agent_sponsor`), a deleted
      sponsor does not come back. No route does it today.
15. **A stop that somebody set stays.** A freeze, a manual lock or a gate that
    somebody set after the backup stays in force after the restore.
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
    - A gate that somebody only changed after the backup is not covered. The result
      counts it.
    - A restore into an installation that never held a namespace is the exception, as in
      decision 9. It has no stop to keep.

For decisions 13 to 15, the check and the result of the restore give the count of each
kind.

## Questions to the owner

Question 3 has the answer yes, no or strict. The others have the answer yes or no.
The recommendation is yes to all seven. The build needs the answers to questions 1
and 2. Questions 3 and 4 can wait. Questions 5 to 7 are independent of the others,
and each can have its own build. Until an answer comes, the behavior of today stays
for that part.

1. **Does the line apply: what was shut off stays off (decisions 1 to 4 and 10 to 12)?**
   - Gain: a leaked token that somebody revoked, or a person whom somebody
     disabled, does not come back.
   - Cost, the largest one: a wrong or hostile shut-off stays too. An attacker who
     disables all persons and revokes all tokens is an example. A wrong disabled
     rule of LDAP is a more likely one: it disables each person who tries to sign
     in, except the last administrator. The inactivity sweep with a wrong setting is another. Today a restore
     repairs this. With
     this ADR it does not, and no option turns the line off.
   - The way back from it: an administrator enables each person again and makes new
     tokens. The API enables one principal for each request, and no bulk way
     exists. When every administrator is disabled, decision 8 comes first.
   - Cost: each pipeline whose token was rotated after the backup stops. Today the
     old token works again.
   - This also gives ADR 389 decision 3 a condition. A restore with
     `server:restore-access` still takes `temp_admins` from the backup, but a
     temporary administrator that ended stays ended.
   - The part on notifications (decision 10) applies to each restore, also to one
     that keeps the access tables. Gain: a receiver that somebody took away gets
     nothing more. Cost: a person resumes each such subscription after the restore.
   - The part on Git host accounts (decision 11) applies to a restore that replaces
     the access tables. A link lets an account of a Git host, for example GitHub, run
     comment commands as a person. No link can exist yet, because the server cannot
     make one. Gain: an account that somebody unlinked does not act as the person
     again. Cost: a person whose link was deleted by mistake, or lost through the undo
     of a restore, links the account again.
   - The part on connections to a Git host (decision 12) applies to each restore. A
     connection lets the jobs of a namespace use its repositories, for example on
     GitHub. Gain: a job cannot read the repositories of a connection that somebody
     deleted. Cost: a connection that somebody deleted by mistake, or deleted and made
     again after the backup, is gone. A person makes it again and sets it for each unit
     that named it.
   - When the restore also replaces the access tables, the same rule applies to the
     operator's assignment of a GitHub App installation to a namespace. Gain: a
     namespace that lost an installation does not get it back. Cost: after a move to
     another namespace, neither has it until the operator assigns it again.
   - Not part of the question: the runners and the join tokens of decision 9.
     #6063 does not wait for this answer.
   - With no: the backup decides, as today.
2. **Does a password or a factor work only when both sides hold it (decisions 5
   and 6)?** This changes ADR 70 decision 24, "a restore included": the loss of an
   old passkey does not stop a restore. It also touches ADR 306 decision 3 (owner),
   which refuses a change that leaves no enabled break-glass principal.
   - Gain: an attacker who set a password or a passkey is out after the restore,
     and an old password that leaked does not work again.
   - Cost: some persons need an administrator after each such restore. They are the
     persons who changed the password, replaced or deleted the last factor, or added
     a first factor after the backup.
   - Cost: possibly no break-glass account works after the restore, until somebody
     adds one.
   - An installation that signs in only through SSO has no local password, so the
     password rule touches nobody there. The factor rule touches only a person who
     has a passkey or a TOTP factor in OpenDustpan.
   - With no: passwords and factors come from the backup, as today.
3. **Does the enable of a disabled person need a fresh authentication, except for
   the temporary administrator of a recovery?** The answers are "yes", "no" and
   "strict". Strict means: no exception, and two restarts. No ADR covers the enable
   today, and the server asks for no fresh authentication. ADR 372 decision 6
   (owner) allows "exactly two steps", so with yes the enable is one more step. The
   question applies only with `freshAuthEnabled` on.
   - Gain: a stolen access token, or an old session of an administrator, cannot
     bring back a person whom somebody disabled. A grant and a new group member
     already need the fresh authentication.
   - Cost: a script that enables persons with an access token gets the answer 403.
   - Cost: a stolen token of a temporary administrator can enable persons within
     its reach. It can do this today too.
   - The exception does not cover a disabled break-glass account. The enable route
     has no check for such an account today, and the build adds it.
   - The restarts in decision 8 follow from the answer:

   | Answer | LDAP, or one disabled administrator | Every administrator is disabled |
   | --- | --- | --- |
   | Yes | 0 | 0, or 2 when the password is lost too |
   | Strict | 2 | 2 |
   | No, as today | 0 | 0, or 2 when the password is lost too |
4. **May a temporary administrator make a password reset code after a recovery?**
   ADR 372 decision 6 (owner) allows "exactly two steps" with no fresh
   authentication. This would be one more step. The reason, the reach check, the
   audit entry and the review stay.
   - Gain: with no SSO provider, the way back in becomes one step. The first
     administrator gets a reset code. The new local user, its deletion and the two
     restarts are not needed.
   - Cost with `freshAuthEnabled` on: today a stolen token of a temporary
     administrator cannot take over an account, because the server answers 403.
     With the reset code it can, for each account within its reach.
   - Cost with `freshAuthEnabled` off, the default: small. The token can already
     grant the role to a new user. It ends after 1 hour by default and after 24
     hours at the latest.
   - With no: the steps of decision 8 stay. Decisions 5 and 6 work with them.
5. **Does an access to data that somebody took away stay away (decision 13)?** It covers
   the egress allowlist, the proxy rules, the collection of a stack or workspace, the IP
   allowlists, the output sharing rules, the triggers, and the releases and keys of the
   registry.
   - With yes:
     - The live allowlists and proxy rules stay as they are.
     - A deleted sharing rule or key does not come back. A trigger that somebody disabled
       or deleted comes back disabled. A revoked release stays revoked.
     - A stack or workspace stays in its live collection, but only in a restore that keeps
       the access tables. In a restore that replaces them, it goes back to the collection
       of the backup, with the grants of the backup. The live collection with the old
       grants could give an access that neither side gave. The check and the result count
       these stacks and workspaces.
   - Gain: an access that somebody took away does not come back, except through a
     collection in a restore that replaces the access tables.
   - **Cost: a list that somebody made wider after the backup stays wide, also after a
     hostile change.** "Wider" includes a list that somebody emptied or deleted, and a
     switch that somebody turned off. A person must make the list narrower again. For the
     IP allowlists, the check before the restore shows on which side more addresses can
     pass. For the egress allowlist and the proxy rules, it shows only a count.
   - Cost: a restore does not repair a wrong delete of a sharing rule or a key. A person
     makes it again.
   - With no: the backup decides, as today. The restore guide tells the operator what
     to check.
6. **Do the stricter limits for access tokens and sessions stay, in a restore that
   replaces the access tables (decision 14)?** The limits are, for example, the longest
   lifetime of a token and the longest session.
   - With yes: for each limit, the stricter value of the backup and of the live data
     applies.
   - Gain: a restore does not make a limit weaker.
   - Cost: a limit that somebody set too strict by mistake stays. An administrator
     changes it.
   - With no: the backup decides, as today.
7. **Does a stop that somebody set after the backup stay (decision 15)?** The rule: a
   freeze, a manual lock or a gate that somebody set after the backup stays in force
   after the restore. "Gate" includes approval rules, approval
   defaults, ownership rules and access limits. This is for each restore.
   - Gain: no job and no change runs that somebody stopped.
   - Cost: a wrong or hostile stop stays too. A person with the permission ends it.
   - Not covered: a gate that somebody only changed. It comes back as the backup holds
     it, and the result counts it.
   - With no: the stop is gone, as today.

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
  token back with one flag. This version does not have it.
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
- With #5964, a restore ends every console session. So every person signs in again, and
  a lost password takes effect at once.
- Trust rules come from the backup, also one that somebody deleted after it. The
  list of decision 7 shows it.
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
  passkey. The build does this step before the rule of the restore.
- **Later, not in this build:** a reset code by email. Its conditions are: the
  address comes from the backup, and the link comes from the running
  configuration. The server sends no email in maintenance mode. The mailbox alone
  never gives back both the password and the factor.
- The store test for revocations outside the stay, the restore guide and the
  specs `mfa` and `server-restore` change with the build. The build needs an
  OpenSpec change, with hostile cases for each decision on SQLite and
  PostgreSQL.
