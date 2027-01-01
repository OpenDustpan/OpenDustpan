# Code rules

A code rule is a rule that the server applies and that no grant, setting or
administrator can change. Each rule here names what the server refuses or
shows, and what a person sees. Read this page to learn why the server refused an action
that a grant seems to allow.

Some entries quote the reason of an audit entry. The refusal guard of a route
appends ` on <route>` to such a reason, where the route is the pattern of the
mux, or the method and the path when the mux sets no pattern. When the guard held
back refusals, it also appends `; N further refusals since the last entry`.
The whole reason holds at most 500 bytes. An entry here says "with the route
suffix" for each reason that gets this text.

## Bootstrap admin token

- The bootstrap admin token holds every action on the installation by a code
  rule, with no stored grant record. It stays valid until the operator deletes it
  from the configuration and restarts the server. It does not end when the first
  administrator is made (see First administrator).
  The access-review export shows it as a row with source `"code-rule"` and
  rule `"bootstrap admin token"`, with no grant ID, no creator and no time.

## First administrator

- The route `POST /api/server/first-administrator` accepts only the static
  bootstrap administrator, and only while the marker "first administrator
  made" is not stored. A personal token, a temporary administrator, a
  console session and an administrator of an embedder's own authenticator get
  a refusal. After the marker, the route answers 409 with
  the code `first-administrator.already-made`.
- The code is 32 bytes from the system random source. The server stores a
  digest only, compares it in constant time, and never writes the code to a
  log, an audit entry or an error text. One code is valid at a time, for 10
  minutes, for one use, for the role `site-administrator` on the installation.
- The redeem (`POST /api/server/first-administrator/redeem`) needs a console
  session with its CSRF value and a fresh sign-in. An access token gets 403
  `mfa.fresh-step-required`. The setting `freshAuthEnabled` does not apply.
  One transaction makes the grant, spends the code and stores the marker. A
  failed audit write changes none of the three.
- The principal must be a live, enabled person. A break-glass account, a
  temporary administrator, a service principal and a `dev:` subject get 400
  `first-administrator.principal-invalid`
  ([Make the first administrator](../guides/first-administrator.md)).
- The marker travels in a backup. The code never does.

## Sensitive actions

- Each action of the operator, the administration and the delegation families
  is sensitive, except each read-only server action (`server:read-*`), which
  cannot raise a privilege. A new action of those families is sensitive with
  no other change, and an action that no family classifies is not sensitive.
  Code that must fail closed on an unknown action reads the family itself,
  and a person sees the effect in the `protected` flag of a group. The flag
  is `true` when the group holds a sensitive action on the installation or on
  a principal of the installation. It is also `true` when the group holds a
  data action there that the roles `viewer` and `auditor` do not hold: such a
  grant can act on each namespace. A new data action protects a group until the
  code lists it as read-only. A read that meets an unknown action
  (`access.ErrUnknownAction`) answers 500 with the code `server.internal`,
  never `protected: false`. A read that meets an invalid input answers 400
  with no code. Invalid inputs are an object with no kind, an object with an
  unknown kind, a group ID that is empty or not valid, more than
  `principal.MaxLimit` group IDs, and a group on the page with no flag. A
  create or a change that cannot compute the protected flag of the stored
  group answers `protected: true`, and the server logs a warning with the
  group ID and the type of the error
  ([Groups](../guides/principals-and-groups.md#groups)).
- A group claim that no longer names a protected group suspends the
  membership and does not end it. When the server cannot tell whether the
  group is protected, it suspends the membership. A group claim never ends or
  activates a suspended membership
  ([Groups](../guides/principals-and-groups.md#groups)).

## Settings changes that need a fresh sign-in

- A change of a setting that reduces security (`mayReduceSecurity` is `true`
  on the setting) needs a fresh authentication. A server that has no console
  sign-in asks for none, and the change runs with no fresh authentication.
  The server has no console sign-in when it has no provider in its
  configuration, no dev sign-in, and no store that keeps sessions with a
  valid public URL (https, or http on a loopback host). The sign-in runs
  with zero stored providers. The dev sign-in counts when it is set. The
  rule does not read the installation kind, but the server accepts a dev
  sign-in only on an installation of kind dev. The code evaluates only this
  condition. It does not read the setting of built-in MFA or the list of SSO
  providers. This rule stays because such a server has no sign-in step to
  ask for.
- The effective value is the field `consoleSignIn` of the capabilities
  document: `configured` and the `condition` that decides it. Each change
  that the rule lets through writes the normal audit entry of a settings
  change with the changed keys, and the change `freshStep` with the value
  `not asked: the installation has no console sign-in: <condition>`.
- One change is an exception. A server that has no console sign-in answers 403
  with the code `mfa.fresh-step-required` to a change of `freshAuthEnabled`
  from on to off, and writes an audit entry with the outcome `denied`. It
  answers the same to a delete of the database value `true` under a lock to
  on. This rule stays because the change turns off each other fresh step. The
  start option `--fresh-auth-enabled=false`, its variable or its configuration
  file key turns the setting off there. A restore of a backup also replaces the
  stored value, and it asks for no fresh step. A lock to on keeps the setting
  on after a restore.
- A server that has a console sign-in answers 403 with the code
  `mfa.fresh-step-required` to a change with no fresh authentication
  ([Changes that need a fresh sign-in](../guides/settings.md#changes-that-need-a-fresh-sign-in)).

## Git host links

- Only a person in a console session makes or accepts a link. A principal
  that is not a person, a disabled person and a break-glass account get 403
  with the code `git-host.link-person-required`. On the accept, the server
  tests the freshness first, so a request with no console session, for
  example one with an access token, gets 403 with the code
  `mfa.fresh-step-required`. A session whose sign-in is older than the token
  freshness window gets the same answer. The answer also covers a window of
  0, a window out of range, a policy read that fails, and a sign-in dated in
  the future ([Git host account links API](git-host-links-api.md)).

## Git host event receipts

- The table of event receipts holds at most 100000 rows. A counter row,
  which each write of the table changes in the same transaction, keeps the
  bound exact for concurrent deliveries and costs the same at any row count.
  A receipt that would make the count pass the bound is refused with the
  error `receipts-full`, and nothing is stored. A receipt that hits a key of
  an earlier delivery is a duplicate, also when the table is at the bound,
  because it adds no row. A restore leaves the receipts and the counter empty.
- A receipt and the operation that acts on its event commit together. An event
  whose operation exists already, and whose receipt is gone, is refused with the
  reason `already-handled`: nothing is stored and nothing runs.

## Break-glass accounts

<!-- code-rule: principal.ErrNoWorkingBreakGlass -->
- The server refuses to disable or delete the last enabled break-glass account
  with 409 and the code `principal.no-working-break-glass`. The request
  changes nothing. Before the answer, the server writes one audit entry with
  the outcome `denied`, the reason `principal.no-working-break-glass` and the
  scope `@server`. Only the principal routes write it. When the server cannot write this entry, it still
  answers 409 and logs the failure
  ([Keep a break-glass account](../guides/break-glass-accounts.md#the-rule)).
- A restore does not replay a disable that would leave no enabled break-glass
  account. The account stays as the restored data holds it, and the server
  writes an audit entry with the outcome `denied` and the reason
  `principal.no-working-break-glass`
  ([Revocations in maintenance mode](../guides/backup-restore-upgrade.md#revocations-in-maintenance-mode)).
- A restore stops with the code `principal.no-working-break-glass` when it
  lowers the count of working break-glass accounts and leaves fewer than two
  ([Other paths](../guides/break-glass-accounts.md#other-paths)).

## Runners after a restore

- A restore gives no access back to a runner or a join token that ended after
  the backup. The server compares the backup with the data before the restore,
  by ID. A retired runner stays retired, a used or revoked join token stays
  ended, a replaced runner key stays replaced, and a drained runner stays
  drained. A runner or a join token
  that the data before the restore does not hold comes back retired or revoked.
  The server writes one audit entry for each, in the scope `@server`.
- One restore is an exception: a restore into an installation that holds no
  namespace and that no earlier restore filled. It keeps the runners and the
  join tokens as the backup holds them, and it answers with the warning
  `restored-runners-active` and one audit entry
  ([Back up, restore and upgrade](../guides/backup-restore-upgrade.md)).

## Keys of the OIDC issuer after a restore

- A restore never makes a signing key active that was not active immediately
  before it. The keys of each namespace from before the restore replace the
  keys of the backup, with their states. When the installation did not hold the
  namespace, when the namespace had another primary installation, or when the
  server cannot read the keys, every key of the backup is deleted, and the
  namespace gets new keys. The server writes an audit entry for each changed
  namespace, in the scope `@server`, which names the keys.
- One restore is an exception: a restore into an installation that holds no
  namespace and that no earlier restore filled. It keeps the keys as the backup
  holds them, and it answers with the warning `restored-issuer-keys-active`
  ([Back up, restore and upgrade](../guides/backup-restore-upgrade.md)).

## Purged and redacted content after a restore

- A restore does not bring back a stack or a workspace that was purged after the
  backup, or a plan or a log version that was redacted after it. The server
  keeps a record of each purge and each redaction. The restore keeps these
  records and applies each of them to the restored data in the transaction of
  the swap. It asks no lock and no gate. The server writes one audit entry for
  each, in the scope `@server`, which names the record.
- Two restores are an exception
  ([Back up, restore and upgrade](../guides/backup-restore-upgrade.md#purged-and-redacted-content-after-a-restore)).
  A restore into another installation finds no record of a later purge or
  redaction. A purge from before the server kept these records has no record in
  the same installation.
- A record of a backup can name content that nobody purged or redacted here.
  When the content was live immediately before the restore, the restore keeps
  such a record without its shred targets, and no restore acts on a record
  without targets. When the content was not live then, the server cannot tell
  whose record it is, and applies it. The server writes one audit entry for each,
  `restore:stop-shred`. A real purge or redaction of the content takes the place
  of the record.

## Notifications after a restore

- A restore ends each notification that waited in the backup, in both kinds of
  restore. The server skips the deliveries that waited, and makes no delivery
  for a notification that had none. It writes one audit entry with the two
  counts, in the scope `@server`, when one of them is above 0.
- A person can send a skipped delivery again
  ([Send a delivery again](../guides/notification-destinations.md#send-a-delivery-again)).
  The server does not do it by itself
  ([Back up, restore and upgrade](../guides/backup-restore-upgrade.md)).

## Profile revisions after a restore

- A profile revision that somebody retracted after the backup stays retracted,
  in both kinds of restore. The server compares the backup with the data before
  the restore, by the ID of the profile and the document or its digest. When
  the backup holds the document under another number, the revision with that
  number is retracted. When the number names another document in the backup, that
  document is not retracted, and the answer of the restore names it. A revision
  that has the same number and the same document on both sides stays open when
  it was open before the restore.
- A restore can store a retraction with no replacement, when each revision of
  the profile is retracted. A person always names a replacement or gets the
  newest earlier revision.
- A restore moves no tag. The server refuses a tag that names a retracted
  revision until a person moves it. It writes one audit entry for each revision,
  in the scope `@server`
  ([Back up, restore and upgrade](../guides/backup-restore-upgrade.md)).

## Site administrators

<!-- code-rule: access.ErrLastSiteAdministrator -->
- The server refuses each change that leaves the installation with no site
  administrator. This covers the delete or the disable of the last site
  administrator, and the end of the last grant, membership or group that gives
  the role. Only a person counts. The person must be enabled, not deleted and
  in no namespace, and must hold the role through a current grant on the
  installation, directly or through an active membership of a group that
  exists. A grant on a namespace or a collection does not count, and a
  service principal does not count.
- The server also refuses a change that ends the last lasting site
  administrator while a lasting one existed before the change. A lasting site
  administrator holds the role with no end and no condition, is no temporary
  administrator, and can sign in:
  - A break-glass account needs a passkey that is not suspended.
  - Another local user needs such a passkey, or a password while the password
    sign-in is on and the installation has no identity provider. Beside an
    identity provider, the server refuses each password sign-in. The demo user
    never counts.
  - The person of the dev sign-in of `opendustpan dev` never counts.
  - Each other person needs the identity provider that the subject names: a
    provider of the configuration, or an enabled stored provider with no damage.
  This rule also covers a change that takes only the way to sign in: the
  create, the change and the disable of a stored provider, the removal of a
  passkey, and a change of the installation settings. For these changes, the
  audit entry has the outcome `denied`.
  One caller has an exception: a temporary administrator that did not end, with
  its own live access token, can disable a stored provider. The change can hold
  nothing else. The audit entry then has the outcome `success` and the reason
  `sign-in-provider.no-administrator-left`, and the answer has a warning. This is
  the way back when the provider is broken or in wrong hands. In maintenance mode
  the exception holds too.
- In both cases, the server answers 409 with the code
  `access.last-site-administrator` and changes nothing. The store counts the
  administrators in the same transaction as the change. The store does not
  refuse a change when the count is already 0 before the change. The refusal
  of the end of a principal, a membership, a group or a grant
  writes an audit entry with the outcome `failure` and the reason
  `access.last-site-administrator`
  ([Delete a principal](../guides/principals-and-groups.md#delete-a-principal)).
  Three paths differ:
  - A sign-in through an identity provider that reports the last
    administrator as disabled keeps the person. The server refuses the
    sign-in with the outcome `failure`. The entry stores the text `identity
    provider reports the last administrator as disabled, and the server keeps
    the person` as a change with the key `reason`, with no route suffix. The
    server uses the same reason when the disable returns
    `principal.ErrNoWorkingBreakGlass`.
  - When a group claim at sign-in would end the last membership that gives the
    role, the membership stays and the server answers no 409. The server
    writes an entry with the action `group-claim:refuse-member`, the outcome
    `denied` and the object `group:<id>`. The entry stores the text `the
    removal would leave no site administrator` as a change with the key
    `reason`, not in the reason field of the entry.
  - The expiry of a temporary administrator (`ExpireTempAdmin`, the same in
    both dialects) runs no site administrator guard. In one transaction it
    ends the record of the temporary administrator (`tempadmin.ErrExpired`
    when the record already ended, `tempadmin.ErrNotFound` when none exists),
    disables the principal, ends the grants of the principal and the grants
    held on it, ends its group memberships, and ends its live tokens, which
    are the tokens that no one revoked or disabled and whose expiry is later
    than the time of the expiry. It does this also when the principal is the
    last site administrator. One rule keeps a way in: when the principal is the
    last enabled break-glass person of its scope (its namespace, or the
    installation), the expiry ends the record and keeps the account enabled,
    with its grants, group memberships and tokens, and the audit entry has the
    outcome `denied` and the reason `principal.no-working-break-glass`. In
    maintenance mode it writes the expiry to the revocation journal, and a
    restore replays it with the same rule. It writes the audit entry in the
    same transaction.
  - The server warns before a temporary administrator expires as the last site
    administrator who can sign in. A job on a schedule looks for such an
    expiry each 5 minutes, from 30 minutes before it. Each time, it writes one audit entry
    `temp-admin:expiry-warning`. The first time, it also records one
    notification `site-administrator.last-expiring`. The job runs as the
    service principal `housekeeping:temp-admin-expiry`, with its stored grant.

## Grants and roles

<!-- code-rule: access.ErrEscalation -->
- A person cannot give more than they hold. The server refuses a change that
  gives more on its object than the person who makes it holds there. This
  covers the create and the revoke of a grant, the create and the update of
  a role, the delete, the enable and the disable of a principal, the changes
  of a group and of its members, a group change that would lift an access
  limit, a gate, an approval rule or an approval default that names the
  group, the grants on a
  service principal, and the delegation and token actions. The server
  answers 403.
  The code depends on the path:
  - The move of a unit into a collection answers `access.denied` with the
    message `forbidden`.
  - A member add first tests the grants of the group. A refusal of that test
    is a plain refusal: 403 with no catalog code and the text of the error. A
    member add then tests the reach of the group over service principals. A
    group grant that reaches a service principal outside the reach of the
    caller answers `access.denied`. The same answer applies when the server
    has no reach port and the caller is not an administrator.
  - In an installation that keeps no grants, the guard allows only an
    administrator to change who holds grants. Any other caller who adds a
    member, deletes a principal or makes a similar change gets `access.denied`
    with the message `forbidden`.
  - In other cases the answer has no catalog code.
  - The grant routes, the role routes and the revoke route write a denied
    audit entry. When the error names missing actions, the reason is
    `outside the reach of the caller: <action> on <object>, ...`, with at most
    20 actions and then `, and N more`. Else the reason is
    `grant gives more than the granter holds`. Each reason gets the route
    suffix. The reason holds at most 20 actions, and the byte budget of the
    reason can give a shorter list. The limiter can suppress the entry, and
    the server writes none for an empty subject. When the namespace of the
    entry does not exist, the entry moves to the installation scope and the
    reason ends with ` (namespace <name> does not exist)` after the route
    suffix.
  - The principal routes and the group routes write no denied entry. The
    exception is `principal.ErrNoWorkingBreakGlass`, which writes a denied
    entry (see the break-glass rule above).
  - A failed change on a grant route, a role route or the revoke route also
    writes a second entry with the outcome `failure` and no reason, when the
    change names an object. A failed change on a principal route or a
    group route writes a `failure` entry when the change has a record. That
    entry holds the reason of the missing actions for any escalation refusal
    that names at least one missing action.
- A principal service that has no port for the setting
  `access.installationGrantsReachNamespaces` uses the default value `true`.
  The server gives the port to its principal service when the server keeps
  grants, or when its authorizer reads the setting. A server that keeps no
  grants has no grant on the installation that the setting can limit, and only
  an administrator changes a principal there. A program that builds its own
  principal service with the SDK and gives no port gets the value `true` for
  the list of the principals and for each change to a principal of a
  namespace ([Grants on the installation and
  namespaces](../guides/roles-and-grants.md#grants-on-the-installation-and-namespaces)).
- An access limit holds for a housekeeping principal only when the text of the
  limit holds the value `"server"`, or when the server cannot use the text. Each
  other access limit does not hold for it
  ([Limits and the work of the
  server](../guides/state-write-gates.md#limits-and-the-work-of-the-server)).
- A revoked housekeeping grant stays revoked. The server writes these grants
  only at the install and when it creates a namespace, and never writes them
  again for that namespace.
<!-- code-rule: access.ErrBuiltIn -->
- A built-in role cannot be changed or deleted. The server answers 409 with
  no specific code. The server writes an audit entry with the outcome
  `failure` and no reason.

## Access tokens

<!-- code-rule: accesstoken.ErrSignInRequired -->
- An access token cannot create or rotate an access token. A token that
  made tokens would outlive its maximum lifetime and a revoke. The server
  answers 403 with the code `token.requires-sign-in`.
<!-- code-rule: accesstoken.ErrNotOwnToken -->
- A person creates and rotates only their own personal tokens, after a
  sign-in, whatever grant they hold. The refusal is a denial (403) with the
  code `access.denied`. On an own-scope route, the token of another person
  answers 404, so the route tells nothing about it. One exception exists: the
  host recovery issuer (`HostIssuer.Recover`) makes the first token of a new
  temporary administrator. The store inserts it only when the person
  is at most 5 minutes older than the token (`HostFirstTokenWindow`), a
  temporary administrator record covers the expiry of the token, and the
  person holds no token of any status. Any other host token gets the same denial.

## Damaged sign-in providers

<!-- code-rule: signinpath.ErrOnlyDamagedLeft -->
- The server refuses to disable or delete the last identity provider that can
  sign a person in while an enabled provider with damaged settings stays.
  The server answers 409 with `local-user.no-sign-in-path` and writes a
  `denied` audit entry. The password setting alone cannot make this safe.
  Fix, disable or delete the damaged provider first, or add another
  provider that can sign a person in.
- A temporary administrator with a live token can disable the last sound
  provider if the request changes nothing else and
  `signIn.localPassword.enabled` is not `false`.
  [Recover access](../guides/nobody-can-sign-in.md).

## Local passwords and passkeys

<!-- code-rule: localuser.ErrOwnAccount -->
- An administrator cannot reset their own password through the administrator
  route. The server answers 403 with the code `local-user.own-account` and
  writes an audit entry with the outcome `denied` and the change cause
  `own account`. When the server has no console sign-in, the answer is the
  error code of the cause first (for example `local-user.public-url-required`
  when the server has no public URL), and when password sign-in is off,
  the answer is `local-user.password-sign-in-off`. The service refuses the
  delete of the own password too, but no administrator route calls it. A person changes
  their own password with the change-password route.
<!-- code-rule: localuser.ErrLastCredential -->
<!-- code-rule: mfa.ErrLastCredential -->
- The store refuses a change that deletes the last sign-in credential of a
  local person.
  - The store refuses the delete of a password always, also when the person
    has a passkey. A missing user, person or password answers not found, and
    the demo user answers its own refusal, before this one.
  - The store refuses the delete of a local user while the user has a
    password.
  - The store refuses the delete of a passkey when the person would keep no
    passkey that is not suspended and the person is a break-glass account, or
    has a local user with no password. A suspended passkey does not count. A
    person with no local user, for example one who signs in through an
    identity provider, can delete the last passkey.
  - The server answers 409 with the code `local-user.last-credential`. Only
    the delete of a passkey has a route. The service method that deletes a
    password has no route. No service method deletes a local user, only the
    store does.
  - The delete of a passkey of the demo user answers 409 with the code
    `local-user.demo-fixed` first.
- One person holds at most 20 passkeys (`mfa.MaxPasskeys`). The server
  answers 409 with the code `mfa.passkey-limit` and the argument `limit`.
- The limits of the sign-in with a passkey are fixed numbers in the code. The
  settings of the installation show them in `passkeySignInLimits`: see
  [Limits of the sign-in](settings-api.md#limits-of-the-sign-in).

## Break-glass accounts: kind and review

<!-- code-rule: principal.ErrBreakGlassKind -->
- Only a person can be a break-glass account. A write that sets the flag on
  a principal of another kind fails validation. The rule is in
  `Principal.Validate`, which the service calls on a create and on an update,
  and in the store create of each dialect. The service never sets the flag.
  A response that carries this error answers 400 with the code
  `principal.break-glass-kind`.
<!-- code-rule: principal.ErrBreakGlassPassword -->
- A break-glass account has no local password. No request sets the
  break-glass flag on a person that exists, and the store of each dialect
  refuses a password, a set-up code and a reset code for a break-glass
  account. A restore is the one write that can bring both, so the restore
  refuses data that holds a break-glass account with a local password. It
  stops with the code `principal.break-glass-password` and changes nothing
  ([Other paths](../guides/break-glass-accounts.md#other-paths)). A response
  that carries this error answers 409 with the same code.
<!-- code-rule: accesstoken.ErrBreakGlassToken -->
- A break-glass account gets no access token, because a token lives longer than
  the console session. The server refuses to make or rotate a token of the account with 403
  and the code `break-glass.no-access-token`, and writes a failure entry
  with this code as the reason. It
  refuses each request with a token that the account already has with 401, and
  the audit entry has the reason `break-glass account`
  ([No access token](../guides/break-glass-accounts.md#no-access-token)).
<!-- code-rule: breakglass.ErrSelfReview -->
- A person who took part in a break-glass use cannot record the verdict of its
  review. The rule compares the reviewer, without case, with the subject of
  the use, with each person of the use, and with each `ActAs` entry of the
  reviewer and of the verdict. The review store refuses the verdict with
  `ErrSelfReview`. A response that carries this error answers 403 with the
  code `break-glass.self-review`. Limit: no production code fills `ActAs` yet. The server
  fills only the people of a use, and only for a temporary administrator. The
  rule does not yet cover a principal that could act as the person.

## Directory groups and sign-in targets

<!-- code-rule: principal.ErrManagedByDirectory -->
- The API cannot change the members of a group that a directory keeps. The
  directory sync is the source of truth. The server answers 409 with the code
  `principal.managed-by-directory`. The refusal writes the generic failure
  entry of the change, with no specific reason.
<!-- code-rule: principal.ErrNotSignInTarget -->
- A sign-in through an identity provider, and a disable by an identity
  provider, apply only to a person. A principal of another kind (service,
  workload or agent), a principal of a namespace, a break-glass account and a
  temporary administrator are never a target. The server refuses the sign-in
  with the outcome `denied` and the reason `principal cannot sign in through
  an identity provider`. It refuses the disable with the outcome `failure` and
  the reason `identity provider reports a principal as disabled that it cannot
  manage`. The audit log records the reason of each.

## Jobs and agents

<!-- code-rule: workspace.ErrWholeUnitLocked -->
A state upload needs the whole workspace lock if the local wrapper holds
it, the lineage changed since the plan, the upload changes the lineage,
or the state has data resources or an encrypted envelope. A change to a
top-level field or provider also needs the lock. A local run without the
wrapper cannot upload while a runner applies a change. A strict claim is the
exception for data resources and top-level fields: no other claim is live, so
its job uploads the whole state. While a strict claim is live, every state
write of another caller needs the lock. The server answers
423 `state-version.whole-unit-locked`, stores no new state version and
records `unit:write` with outcome `denied` in the audit log.


<!-- code-rule: identity.ErrJobTokenPhase -->
- A job token can use only a fixed list of actions on the unit of its job. No
  grant of the person who started the job adds an action. Before the phase
  passed the apply decision, the list is `unit:read`, `unit:read-outputs`,
  `unit:read-secrets`, `unit:decrypt`, `unit:write`,
  `unit:claim-register` and `job:read`. The action `unit:write` is then for the
  lock of the plan, or for the lease of a Pulumi preview: the server refuses
  each state write of such a phase. The job registers the apply claim of its plan
  with `unit:claim-register`, because the apply phase of an OpenTofu job opens only with an
  accepted claim. A Pulumi job needs no claim. After the apply decision, the list also has
  `unit:encrypt`, and the job can write state. A job never changes the tags of a
  stack, in any phase. A job also never puts or ends a manual
  lock. A job cannot force the release of a workspace lock, even its own. The
  reason: a plan runs code of the unit before a person approves a change, and
  no job can approve itself, start a job, give access or change the settings of
  its unit. The server answers 403 with the code
  `access.denied` and writes an audit entry with the outcome `denied`.
- A job token can call only a fixed list of routes. [Routes of a job
  token](../guides/job-token-routes.md) has the list. The server answers 403 with the
  code `access.denied` on each other route, before the route does any work. The audit
  entry has the action `caller:use-route` and the outcome `denied`, and its reason
  names the route. The reason for the rule: an action such as `unit:read` opens more
  routes than a run needs, and a new route is closed to a job until a change opens it.
- A job token can read the document of its own job, and of no other job. The document
  has no login, no approver group, no comment and no reason, because a step of a plan
  can read it. For another job, the server answers the 404 of an unknown job and writes
  an audit entry with the outcome `denied`.
- A job token can also read the entitlement set of the organization of its job,
  because OpenTofu with a `cloud` block reads it at its start. The person who
  started the job must still have a grant that opens the namespace. The answer
  names that grant in the header `X-Dustpan-Grant-Id`, and the item of the token
  limit, `entitlement-set`, in the header `X-Dustpan-Token-Limit-Item`. The field
  `tokenLimit` of a job lists each action and each start-up read of its token. For another organization,
  the server answers the 404 of an unknown organization and writes an audit entry
  with the outcome `denied`.
- A job token can also read `GET /api/user`, because the Pulumi CLI reads it at its
  first sign-in. The answer has only the name of the job and the organization of the
  job. It has no name, no email address and no other organization of the person who
  started the job. That person must still have a grant that opens the namespace. The
  item of the token limit is `user`. The Pulumi CLI also reads
  `GET /api/user/organizations/default`. A job token gets the organization of its job there, under
  the same conditions. The item is `default-organization`. Only the method
  `GET` works, and `HEAD` does not. The server answers 403 to a refused read and
  writes an audit entry with the outcome `denied`. The entry is in the audit log of the
  server, not of the organization. The server can join equal refusals of one minute
  into one entry.
- An answer to a job token does not name a person who holds a lock, made a state
  or registered a claim. It names the job that did it, or `another-principal` when
  no job did. This covers the routes of the Pulumi CLI, of OpenTofu and of the claims.
  The reason: a plan runs code of the unit before a person approves a change. A
  person who reads the same object sees the name, and the audit log keeps it.
<!-- code-rule: stack.ErrJobNotOwn -->
- A job starts and cancels only a Pulumi update that it created itself, and it
  restores no older state. The update of the person who started the job, or of
  another job of that person, is not its own. The reason: a job token has the
  subject of that person, so the subject alone cannot tell them apart. The
  server answers 403 with the code `access.denied` and writes an audit entry with
  the outcome `denied`.
<!-- code-rule: identity.ErrJobCanceling -->
- After a user cancels a job, its job token can only write state under the lock
  that the job took itself, release this lock, and encrypt values for its own
  stack while a step of its apply phase runs. A plan phase can only release the
  lock. No grant of the person who started the job adds an action. The reads that a
  tool makes at its start are refused too. The token ends
  when the job ends, at the latest 12 minutes after the cancel. The reason: a
  tool that stops must save what it already changed, the state of a stack holds
  its secrets encrypted, and a canceled job must start nothing new. The server
  answers 403 with the code `access.denied`, or
  `gate.denied` for a state write of a plan phase, and writes an audit entry with
  the outcome `denied`. A write under the lock of another caller gets 409 or 423.
<!-- code-rule: stack.ErrJobWrite -->
- The lease of a Pulumi update that a job started works only while the job is live
  and holds the stack. It ends when the job ends, at the latest 12 minutes after
  the cancel. For an update that changes the stack, the phase also needs the apply
  decision. The reason: a lease needs no job token, so a stopped job could renew
  it and write state without an end. An ended phase claim gives 401. With a
  live claim, a job that fails this rule gets 403 with the code `access.denied`.
  Both refusals write an audit entry with the outcome `denied`.
<!-- code-rule: job.ErrSelfApproval -->
- The principal that started a job cannot approve it, unless a gate of the
  phase sets `allowSelf`. For an approval with an access token, `allowSelf` has no
  effect: a machine never approves a job that it started. The rule also covers a person who approves a job that
  their agent started. The service tests for an agent before it tests for the starter. An agent
  that tries to approve gets `job.agent-denied`, not `job.self-approval`. The server answers 403 with the code `job.self-approval`
  and writes an audit entry for the action `job:approve` with the outcome
  `denied` and the reason `the principal that started the job cannot approve it`,
  with the route suffix.
<!-- code-rule: job.ErrAgentDenied -->
- An agent cannot approve or confirm a job, cannot ask for break-glass, cannot
  fire a trigger, and cannot start a job that its agent mode does not allow.
  The server answers 403 with the code `job.agent-denied`. A refused approval,
  a refused start and a refused confirm write an audit entry with the outcome
  `denied` and the reason `an agent cannot do this`, with the route suffix.
  The action is `job:approve` for an approval and the start action of the job
  for a confirm. For a start, the action is the start action of the planned
  job when the refusal names it, else `unit:run-plan` on the unit of the
  request. The drift start route answers the same 403 and writes a
  `denied` entry with the reason `an agent cannot do this`, with the route
  suffix, the action `unit:run-plan` and the unit. The trigger route answers
  the same 403 and writes no audit entry. Limit: no production code sets a
  non-empty agent on the actor of a start, an approval, a confirm, a drift
  start or a trigger. The agent rules guard the service, and no route reaches
  them today.
<!-- code-rule: job.ErrNotRequester -->
- Only the person who asked the agent for a job can confirm it, whatever
  grant another principal holds. The rule applies to a verdict of approve
  only. The service runs its tests in this order: the start action, the state
  of the job, the agent, and then the requester. The server answers 403 with
  the code `access.denied` and writes an audit entry with the outcome
  `denied` and the reason `only the person who started the job can confirm
  it`, with the route suffix.
<!-- code-rule: job.ErrPersonNeeded -->
- Only a person can start an apply after a `warn` of the gates. The person acts
  with a session or an access token of their own. A service, an agent, a job, a
  CI token and the bootstrap administrator token cannot start it, whatever grant
  they hold. A person with no active record, for example a disabled one, cannot
  start it. On a production installation, a user of the development sign-in
  cannot start it either. The service tests the start action first. A caller
  without it, and each job token, gets 403 with the code `access.denied`. Each
  other refusal of this rule answers 403 with the code `job.person-needed`. It
  writes an audit entry with the start action of the job, the outcome `denied`
  and the reason `only a person can start an apply after a warn`, with the
  route suffix. The reconcile tests the development sign-in again before it
  dispatches the apply. If it refuses the start there, the job waits with the
  reason `plan-gates`.
<!-- code-rule: workspace.ErrClaimNoApply -->
- Only a job with an apply phase registers an apply claim. A claim reserves
  resources for an apply, so the claim of a job that only plans would block the
  applies of other jobs. The server answers 403, stores no claim and writes a
  denied audit entry. The rule does not apply to the local wrapper, which acts
  for a person and names no job.
<!-- code-rule: job.ErrSecretsWithheld -->
- A job of a workspace with an attached profile starts only from a protected
  branch of the connection and the repository in the settings of the workspace.
  The defaults of the namespace count too. A start that names a commit, another
  branch, another connection or another repository starts no job, also when the
  caller holds each action. The reason: a person who may start a job could run
  their own code with the secrets of the workspace. The server compares the ID
  of the connection and the exact path of the repository. It answers 409 with
  the code `job.secrets-withheld`, and the message names what differs. The
  start also needs an approved code location that is this connection and this
  repository, as the next rule says. The audit
  entry has the outcome `denied` and the reason `the code is not a protected
  branch of the repository of the unit, and a profile covers the unit`, with
  the route suffix.
- A change of the code location of a workspace that a profile covers needs
  `profile:attach` and `profile:open` on each profile that covers it, and
  `profile:open` on each profile that these import. The profile can cover the
  workspace through its collection or its namespace. `unit:manage` is not
  enough. The code location is the effective Git host connection and the
  repository. The first location of a workspace needs the same actions. Only
  for a profile that is attached to the collection of the workspace,
  `collection:create-unit` on the collection is also enough: this action
  already lets a person make a workspace in the collection with any location.
  The reason: a person who may change the settings could point the workspace at
  their own repository, and its jobs would get the profile. The server stores
  the approved location with the settings. A new default connection of the
  namespace changes the location with no approval, so the jobs do not start
  until a person with these actions saves the settings and names the connection
  in them. A save that does not name it approves nothing. The server
  answers 403 with the code `access.denied`, and writes a denied audit entry.
<!-- code-rule: workspace.ErrClaimRequired -->
- A write of an apply phase needs an accepted claim of the job on the
  workspace. The writes are: start a step, add a log chunk, end a step and
  finish the phase. A refused claim, an ended claim and no claim all deny the
  write, and nothing is stored. The job layer also denies the write when the
  runner lost the lease of its phase claim, because the claim of a job has no
  lease of its own. The job layer returns the sentinel
  `job.ErrApplyClaimRequired`, and the claim registry returns
  `workspace.ErrClaimRequired`. The tool decides what the apply needs: an
  OpenTofu job needs an accepted claim, a Pulumi job needs none, and a job of
  any other tool is denied. A plan phase has no such gate. The reason: two
  applies on the same workspace addresses must not run together, and a refused
  claim must not start an apply. The server answers 409 with the code
  `claim-required`. Each denial of an apply writes an audit entry with the
  outcome `denied`, with the job ID, the phase and the claim state or the
  blocking claim ID. When the job layer cannot confirm the claim, for example
  because a store does not answer, it denies the write, and the audit entry has
  the code `claim-check-failed`. A denial stays a denial when the audit write
  fails.
- The third refusal of a phase by a runner fails the phase. A refusal is a
  release with a reason such as `image-pull-failed`. After the first and the
  second refusal, the runners that refused the phase do not get it for 2
  minutes, when another runner of the pool can take it. The reason: a host with
  a fault must not use up the attempts of a phase while another host can do the
  work. The job shows each refusal and the end of this time in the field
  `refusals` of the phase.
<!-- code-rule: workspace.ErrClaimTooLarge -->
- An address of a claim has at most 256 characters, is valid UTF-8, and holds
  only printable characters. The server refuses a control, format,
  bidirectional or separator character. The handler, the claim registry and
  each store apply the rule alone, and the server answers 422 and stores no
  claim. The reason:
  the reason of a blocked job and the audit log refuse such text, and a refusal
  must always end with the job blocked. The reason of a blocked job holds only
  printable ASCII of the address, cut at 64 characters.

- The server refuses a start on a Git host connection after 10 starts of one caller,
  or 30 starts in one namespace, asked the Git host in 60 seconds and made no job.
  A person sees 429 with the code `job.source-limit` and the wait in the header
  `Retry-After`. The audit log has one denied entry with the reason `too many
  starts asked the Git host and made no job`, with the route suffix
  ([Limit of the starts that make no job](jobs-api.md#limit-of-the-starts-that-make-no-job)).
  <!-- code-rule: job.ErrSourceLimit -->
- A restore ends each open apply, destroy and write-back of the backup, except a
  write-back that waits for its state version. No grant and no setting changes
  this. The reason: a person can have canceled the job after the backup, and the
  backup does not show it. Each ended job has one entry in the audit log
  ([Restore](../guides/backup-restore-upgrade.md)).
- Nobody holds the lock that a restore sets on a workspace. Its holder is
  `housekeeping:restore`, a subject that no principal and no token can have. An
  unlock, a state write and a restore of a state version under this lock get the
  refusal of a locked workspace, also from a request that names the lock ID. Only
  a force-unlock ends the lock. The reason: a job changed the
  workspace and gave no result, so a person must examine the resources first
  ([Restore](../guides/backup-restore-upgrade.md)).
- A job cannot end the lock that a restore sets, also not with a force-unlock and
  a grant of `unit:write-forced`. The server refuses a forced release by a job
  before it reads the lock. A person with that action ends the lock.

## IP allowlists

- At startup and when you create a namespace, the server compares the static
  lock with the last `ip-allowlist.lock-applied` entry of the namespace.
  It records the first lock to off and each subsequent change between off
  and on. A failure to write the entry stops the start or the creation
  ([The switch and its lock](../guides/ip-allowlists.md#the-switch-and-its-lock)).

- For each list request of a principal whose scope covers every object, the
  server reads the namespaces that have an IP allowlist, to leave out the
  namespaces that refuse the client address. The read returns at most 1000
  namespaces. When more than 1000 namespaces have a list, the read fails with
  the error `ipallow: too many namespaces have an IP allowlist`, and the server
  does not cover every object. No setting changes the limit. Then the server
  refuses each list request of a principal whose scope covers every object
  until the number of namespaces with a list is 1000 or fewer
  ([Limits](../guides/ip-allowlists.md#limits)).

## Log of a registry refusal

- The server writes the entry of a refused registry request in the log of the
  namespace only when the principal holds a grant that applies to the namespace.
  Otherwise the entry is in the installation log (`@server`), so a principal with
  no grant cannot add entries to the log of a namespace. The entry with the count
  of repeated refusals follows the same rule. See Denial entries in
  `docs/guides/audit-log.md`.

## Large request bodies

- Large request bodies of the Pulumi CLI and of OpenTofu share one memory budget,
  `--max-body-bytes-in-flight`. A body starts only when its declared size
  fits into the free budget. Then it reserves the bytes that arrived, and more when
  it grows above its declared size, for example after the decompression. A
  compressed body reserves 8 times the bytes that arrived. A stream reserves at most
  8 MiB. So a request that declares a large body and sends nothing takes nothing from
  other people.
- A body that needs more memory than the whole budget while it arrives gets 413,
  because another try cannot succeed.
- With the default settings, one account cannot fill the budget. It can hold about
  68 MiB with one full batch of secrets, so an equally large batch of another person
  can get 503 in that time. Two accounts together can fill the budget, for up to 5
  minutes at a time. For this they must continue to send at least 64 KiB in each 3
  seconds for each body. When you raise `--max-checkpoint-bytes`,
  `--max-secret-batch-bytes` or `--max-state-bytes`, raise the budget too. Else one
  account can hold all of it with one large body. [Find who fills the memory of large
  requests](../guides/observe.md#find-who-fills-the-memory-of-large-requests) tells what
  an administrator does then.
- One person gets at most one half of the budget. A service account counts as a
  person. A job counts for the person or the service account that started it, an
  update for the one that started it, and an upload URL for the one that declared
  the state version. The only running request of a person can use more than one
  half, so that a large state still fits.
- Many bodies can arrive at the same time. A body can then meet a full budget before
  its end. The server ends that request and frees its memory, and the other bodies
  continue.
- A body must keep arriving. The server ends the request when it waited 3 seconds
  for the next 64 KiB of the body, or 5 minutes for the body in all. Only the time
  that the server waits for the client counts. After a refusal in the middle of a
  body, the rest must arrive in 10 seconds. Else the server closes the connection.
- The client of a large request to the Pulumi API must also read its answer. The
  reservation stays until the end of the answer. The server ends the connection when
  the client does not take 64 KiB in 3 seconds, or the whole answer in 5 minutes.
- In each of these cases the server answers 503 with `Retry-After`. The message is
  `server is busy`, `you have too many large requests at the same time` or
  `the request body arrived too slowly`. The answer writes no audit entry. The
  Pulumi CLI tries a 503 again for about 7 seconds.
- Only the size of the budget is a setting. The other values are fixed.

## Time limit of a write in a namespace

- On PostgreSQL, a write keeps its namespace for at most 20 seconds, from the moment
  that it holds the namespace. Then the database ends the transaction. Nothing of the
  write is stored, and the server answers 503 with `Retry-After`. The log names the
  operation. No grant, setting or administrator makes the limit longer. A smaller
  `transaction_timeout` of the database or of its role stays.
- The limit does not include the wait of a commit for a synchronous standby.
- A backup, the restore swap and the migrations have their own limits.
- The settings of the installation show the limit as
  `database.postgres.fencedWriteTimeout`.

## Background operations

- A background operation (a durable operation) whose holder cannot renew its
  claim in time is released at the local deadline of the claim. The server
  counts these releases in a row for each operation. Only an end of a claim by
  the holder sets the count to 0: the operation succeeds, fails, is released,
  or is given back. A renewal that succeeds does not set it to 0, because a
  renewal whose reply comes after its timeout shows nothing about the holder.
  At 5 releases in a row, the next claim ends the operation failed. The last
  error of the operation names the cause: "durable operation holders could
  not renew the claim in time too often". The server also logs one warning for
  each release. No grant, setting or administrator changes the limit of 5.
- A release at the deadline does not count when the last renewal that failed
  returned an error that means that the database cannot be reached
  (`namespace.ErrUnreachable`), or an error that the `Deferred` function of the
  runner matches. The server releases the operation with no count, and the
  count goes to 0. A database gap does not fail an operation with this limit.
- A step that fails because the database cannot be reached
  (`namespace.ErrUnreachable`) gives its attempt back. The server counts no
  failure, and the operation runs again. This holds for every background
  operation that runs again after an error. These jobs are the exceptions:
  - The warning that a temporary administrator expires as the last site
    administrator does not run again after a gap. The next tick of its schedule
    does the work, so that one tick writes at most one audit entry for each person.
  - The warning that a token expires counts a gap as a failure. When the server
    cannot read the permissions of the job in a gap, the job ends failed at once.
    The next tick of its schedule does the work.
  - A sweep that runs on a schedule stops, and its next tick does the rest.
- A statement timeout, a server that refuses more connections and a
  full connection pool count as a failure, and at 5 failures the operation ends
  failed. A pool can be full because its connections stopped answering in a gap.
  A step that waits 30 seconds for such a pool counts as a failure too.
- A failed end of a backup or a restore records `failed` on its operation, in the
  transaction that ends the row. When the server loses the answer of that
  transaction, the next claim finds the record, runs no step and ends the
  operation failed. The audit entries of a failed restore are in the same
  transaction.
- The server writes the end entry of a `store-check` object after the transaction that
  stores the result. When the answer of that transaction is lost, or the instance
  stops before the entry, the audit log has no such entry. The result stays.
- A restore counts each try of its swap before the swap starts. A database gap
  that stops a swap uses one of the 3 tries.
- An expiry is a claim that ends with no end write of its holder. The server
  counts the expiries of each operation, and at 3 it ends the operation failed.
  An expiry does not count when the instance that held the claim wrote a
  heartbeat after the claim expired: that instance lived through a gap, and it
  did not crash. The server compares the two times when an instance takes the
  operation over. It compares them again for each counted expiry before it ends
  an operation with this limit. The log has a line when the count goes down. No grant, setting or
  administrator changes the limit of 3.
- A living expiry is an expiry whose holder wrote a heartbeat after it: the
  instance lived, but the step did not end in the claim. The server counts the
  living expiries since the last recorded step. Only a recorded step sets the
  count to 0. The record of a failure keeps it.
  The expiry of an instance that crashed does not change it. A database gap gives
  one living expiry, because no instance claims while the database is away. At
  20, the server does not run the step again and ends the operation failed. The
  error names the step and the count: "durable operation step did not end". The
  audit log gets one entry with the action `operation:end-stuck-step`. The answer
  of a backup shows the count as `livingExpiryCount`. No grant, setting or
  administrator changes the limit of 20. The limit covers a step that returns
  late, after its claim ended. A step that never returns holds its process, and
  a step that hangs while its claim is renewed has no expiry. A restart of the
  process ends both.
- A restore that reaches this limit after its swap, before the end of the step
  `after-apply`, has the error code `restore.data-not-checked`: the restored data
  is live, and that step did not end. After the end of `after-apply`, the code is
  `restore.data-live`. Before the swap, the code is `restore.stuck-step`. The
  restore never ends succeeded. While the restored data is unchecked, the
  installation stays in maintenance mode. The maintenance answer names the
  restore with `restore.data-unchecked`. After `after-apply` succeeds, the
  restore leaves the mode it entered unless a change of the audit chain waits.
- A restore whose operation ended with no end write gets the same two codes after
  its swap. A record of `after-apply` with no result from an older server
  can also come from a failure. The server then says `restore.data-not-checked`
  unless it has a record of the next step. Before the swap, its text says to
  start the restore again.
- The end of a failed restore and its audit entries are one write. A database that
  is too slow or full for the write counts as a failure, and the next attempt
  writes again. At the last of 5 attempts, the server writes the end without the
  entries, and the log names the restore.
- A restore persists its failure under the claim before the audit entry, the
  cleanup and the end of the row. A replacement worker cannot end that restore
  succeeded. A failure record that does not decode counts as a failure.
- The swap marks the restored data as unchecked in the transaction that makes
  the data live. Only a test that passes clears that mark. A failure before the
  swap or after the tests pass can leave the maintenance mode that the restore
  entered. A failure between the swap and the end of the tests keeps
  maintenance mode until a later restore passes its tests or an authorized
  operator makes an explicit leave. An operator-entered maintenance mode stays.
  While the tests run, no leave succeeds.
- An explicit leave of unchecked restored data names the exact failed restore
  ID. The store compares the ID in the transaction that ends the mode. The leave
  needs the action `server:maintenance` and writes an audit entry with the
  person, the restore, the code and the acknowledged risk. It is an override
  and not a test of the data: the restore stays `failed`, keeps its warning,
  and the health probes disclose no restore details. Another restore whose data
  passes its tests is the preferred way out.
- On PostgreSQL, a write to the backup target that takes more than 15 minutes ends
  the backup failed. The database ends an idle transaction at the same bound. The
  end of a session at a bound of the server is no database gap.
- Before each batch of 100 units or records, the retention sweep sends a query on
  the database connection that holds its lock. When the query fails, the sweep
  stops, and the next sweep does the rest.

## Credential file variables

- A credential file of `exports.files` sets one variable of the tool. The
  variable must be one of these names. The save of a profile and the launcher
  each refuse any other name, and a name appears at most once in a profile.
  The launcher sets the variable to the path of the file, never to its
  content.

| Variable | The tool reads from the path | Source |
| --- | --- | --- |
| `AWS_SHARED_CREDENTIALS_FILE` | the AWS shared credentials file | [AWS CLI environment variables](https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-envvars.html) |
| `AWS_WEB_IDENTITY_TOKEN_FILE` | an OAuth 2.0 access token or an OpenID Connect ID token | [AWS CLI environment variables](https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-envvars.html) |
| `GOOGLE_APPLICATION_CREDENTIALS` | a credential JSON file | [Application Default Credentials](https://docs.cloud.google.com/docs/authentication/application-default-credentials) |
| `KUBECONFIG` | a kubeconfig file | [Organize cluster access with kubeconfig](https://kubernetes.io/docs/concepts/configuration/organize-cluster-access-kubeconfig/) |
| `ARM_CLIENT_CERTIFICATE_PATH` | the client certificate of a service principal | [AzureRM provider](https://registry.terraform.io/providers/hashicorp/azurerm/latest/docs) |
| `ARM_CLIENT_ID_FILE_PATH` | a file with the client ID | [AzureRM provider](https://registry.terraform.io/providers/hashicorp/azurerm/latest/docs) |
| `ARM_CLIENT_SECRET_FILE_PATH` | a file with the client secret | [AzureRM provider](https://registry.terraform.io/providers/hashicorp/azurerm/latest/docs) |
| `ARM_OIDC_TOKEN_FILE_PATH` | a file with an OpenID Connect ID token | [AzureRM provider](https://registry.terraform.io/providers/hashicorp/azurerm/latest/docs) |

- These names are not on the list, on purpose. `AWS_CONFIG_FILE` also sets
  the endpoint and the `ca_bundle`, so it is not only a credential path. A
  variable that holds a credential value, such as `AWS_SECRET_ACCESS_KEY`, is
  refused, because a variable holds only a path.
- Accepted risk: a credential file can run code. An AWS profile can name a
  `credential_process`. A kubeconfig can name an `exec` plugin. A Google
  credential configuration can name an executable source. So a person with
  `profile:write` can run code in the tool steps of the units that use the
  profile. The allowlist does not limit the content of a file.
