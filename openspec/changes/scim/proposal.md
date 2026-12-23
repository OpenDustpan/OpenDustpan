Issue: #4129. Related issues: #2895, #614, #621, #632, #616, #617. Roadmap: `docs/roadmap.md:153` (SCIM).

## Why

**Persona: site administrator.** As a site administrator I want my identity provider to add and remove people and teams, so that each person has only the access they need. Today I create principals and groups by hand. A person who leaves the company keeps the access tokens until I act.

The user path that this change must make work:

1. **API.** The site administrator makes a SCIM connection for one sign-in provider. The answer shows the base URL and the token once.
2. **Identity provider.** The administrator enters both values. The identity provider creates users and groups.
3. **API.** The administrator maps a SCIM group to a group of OpenDustpan. The members of the SCIM group join the group.
4. **CLI.** A person signs in through the same provider and makes an access token. Then `pulumi up` and `tofu apply` work with the grants of the group.
5. **Identity provider.** The provider deactivates the person. The next CLI command answers 401.
6. **Docs page.** The page `docs/guides/scim.md` covers steps 1 to 5 for Okta. It says that Microsoft Entra ID is not supported yet, and why.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A CLI command with a token of a removed person | 401 from the server | `GET /api/server/principals/{id}` shows who disabled the person |
| A SCIM request with no token, a wrong token or an expired token | 401 in the SCIM error form | `POST /api/server/scim-connections/{id}/tokens` (NEW route) |
| A SCIM request after a person revoked the grant of the connection | 403 in the SCIM error form | `GET /api/server/scim-connections/{id}` (NEW route) shows the principal and its grant |
| A create that repeats an `externalId` or a `userName` | 409 `uniqueness` | `GET /scim/v2/{connectionID}/Users?filter=externalId eq "<value>"` (NEW route) |
| A write to a break-glass account or a temporary administrator | 403 in the SCIM error form | the message says to exclude the person from the provisioning |
| A mapping by a caller with less reach than the group | 403 with the code `scim.reach-too-small` | ask a site administrator |
| A mapping to a protected group that does not trust the provider | 409 with the code `scim.mapping-protected` | `PUT /api/server/groups/{id}/trust` |
| An add to a SCIM group whose mapped group became protected later | 403 in the SCIM error form. An alert names the group and the mapping | `GET /api/server/scim-connections/{id}/groups` (NEW route) shows the blocked mapping |
| The sync stops because the maker of the token left | 401 in the SCIM error form. An alert says why | `POST /api/server/scim-connections/{id}/tokens` (NEW route) |
| A create for a person with protected rights | 403 `scim.protected-person`. One critical notification names the person | `GET /api/server/scim-connections/{id}` (NEW route) shows `refusedUsers`. Disable the person by hand when the person leaves |
| A termination of the last site administrator who can sign in | 409 `scim.last-site-administrator`. A critical notification names the person | `POST /api/server/scim-connections/{id}/users/{userID}/termination` (NEW route), after another administrator exists |

## What changes

- A SCIM connection, with its routes under `/api/server/scim-connections`: create, list, read, change, delete, and the create and revoke of a token.
- The SCIM 2.0 routes under `/scim/v2/{connectionID}`: `/ServiceProviderConfig`, `/ResourceTypes`, `/Schemas`, `/Users` and `/Groups`.
- A provisioning port with a conformance suite, and one service that owns the writes.
- A termination: `active: false` or `DELETE` disables the person at once and ends the console sessions. The access tokens stay and do not work.
- The installation setting `identity.revokeTokensOnRemoval`, off by default. When it is on, a termination revokes the access tokens too.
- A record of who disabled a person, with one row for each source. Main keeps only a time.
- The members of a SCIM group feed the group mapping. A SCIM group gives no right by itself.
- An alert for each change of a connection or a token, and a warning 14 days and 3 days before a token expires.

Out of scope:

- A link to a person with protected rights, for example an administrator. The server refuses it. The change `scim-links-to-protected-members` waits for the owner.
- The restore, the unpin and the end after 30 days of a suspended membership (ADR 70 decision 20). Main has no route for them. Until they exist, a person ends the suspended membership and adds the member again.
- Microsoft Entra ID. Its `sub` is different for each application, so SCIM cannot send the subject of the sign-in. A subject from the claim `oid` needs a decision of the owner.
- Bulk, sort, `/Me`, `/Search`, passwords and the Events extension. `/ServiceProviderConfig` says so.
- A connection of a namespace. Main has no setting `identity.principalHome`. See "Open questions".
- The pattern rules of a group mapping (ADR 332 decision 6). They come with the change that adds them for each provider. This change uses explicit mappings (ADR 332 decision 7).
- Console views. The console lives in its own repository.

Depends on the bug fix of the count of site administrators, on the change that makes a group with a data role on the whole installation protected (#2924), and on two open changes: `let-group-trust-identity-provider` (full sync, for the applier) and `refuse-protecting-grant-without-trust-decision` (the grant that makes a group protected). Part 4 of the tasks waits for both. Part 3 waits for the bug fix and for #2924. Parts 2 to 5 wait for the open question.

## Usability

- The administrator copies two values into the identity provider. The answer gives the full base URL.
- A termination cannot be previewed, because the identity provider decides it. An enable brings the person back with the same grants and the groups that the provider still names. The tokens work again, unless the setting revoked them. A suspended membership of a protected group needs a person. The docs page says so.
- The sync stops when the person who made the token leaves. The connection shows when one person made all live tokens, and the docs page asks for a second maker.
- The identity provider shows only the SCIM error. So each error text names the cause in one sentence.

## What main already does

Each fact names its file, line and function on main (39dae46c). The change specifies only the difference.

- Principals have the source `scim`. (`pkg/principal/principal.go (SourceSCIM)`)
- A membership can have the source `scim` with the SCIM connection as its source ID. (`pkg/principal/groupmapping.go:139 (GroupMapping)`)
- One function applies the group values of a source. It handles protected groups, closed groups, trust, suspension and pins. Full sync is not on main. (`internal/store/groupclaims/groupclaims.go:254 (Applier.ApplyGroupClaims)`)
- The removal alert has the source kind `scim-token`. (`pkg/principal/removal.go:31 (RemovalSourceSCIMToken)`)
- The removal alert counts members of each source. (`internal/removalalertsvc/removalalertsvc.go:134 (Service.Record)`)
- The disable of a principal by the API refuses each break-glass account, because it needs a notice, and needs the reach of the caller. It keeps one time and no source. (`pkg/principal/service.go:482 (Service.DisablePrincipal)`)
- A sign-in refuses a break-glass account, a temporary administrator and a principal that is not a person. (`pkg/principal/service.go:829 (Service.SignInPrincipal)`)
- The count of site administrators counts each enabled person with the role, also a break-glass account with no passkey and a temporary administrator. (`internal/store/postgres/queries.sql (CountSiteAdministrators)`)
- A principal has the time of its last sign-in. (`internal/store/postgres/migrations/0168_baseline.sql`, `principals.last_sign_in_at_ms`)
- Main has no SCIM route, no port and no token of the kind `scim`. Proof: `rg -n 'KindSCIM|/scim/' pkg internal --glob '*.go'` gives no line.
- Main has no setting that revokes tokens on a removal. Proof: `rg -n -i 'tokensOnRemoval|removalRevok' pkg internal docs/guides` gives no line.

## ADR check

**ADR 55: Sign-in and provisioning methods in milestone 4** (not owner-tagged; changed by ADR 70, 285, 297, 301, 320, 321 and 403; the current rule is this ADR with those).

- Decision 2: "SCIM implements a provisioning port."
- Decision 4: "Its groups and memberships are the groups of ADR 52." ADR 376 decision 1 says how: with the group mapping of ADR 332. The identity provider names the members, and the mapping names the group of ADR 52 that they join.
- Decision 9: "A removal disables, and revocation is opt-in." ADR 297 changes it: the server disables the person and keeps no session.
- Conflict: none.

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (not owner-tagged; changed by ADR 142, 210, 216, 222, 227, 245, 306, 320, 321, 332, 354, 369, 372, 388 and 403).

- Decision 14: "The identity provider cannot add a member to a protected group. The server refuses the add. A SCIM request gets a SCIM error (RFC 7644)." The change keeps this. It also refuses the mapping, so that the error is rare.
- Decision 16: "A person can set a group, protected or not, to "trusted from the identity provider". Then decision 14 does not apply to the group."
- Decision 18: "One rule for SCIM and for sign-in claims."
- Decision 19: "A termination applies at once. When the identity provider deactivates a user, or sends a SCIM `DELETE` for it, the server disables the user at once, as ADR 55 decision 9 says." The change does this, with four exceptions: (a) the guard of the last site administrator refuses, as main does for each disable and removal; (b) the server refused the link to a person with protected rights, so the provider has no user to deactivate; (c) a linked person became a break-glass account or a temporary administrator later; (d) the connection is suspended after a restore. For (a), (b) and (c), the API lists the person and a critical notification names the person. For (d), it names the connection only.
- Decision 20: "A removal from a protected group suspends the membership."
- Decision 21: "Mass suspensions raise an alert." The alert never stops a removal, so this change has no limit on terminations. The limits of the alert are those of ADR 306 decision 2.
- Decision 22: "The server never links a federated sign-in to an account by an attribute that can change." The key of the pairing is the `externalId`, never `userName` or an email.
- Decision 22: "A change to an identifying attribute of a member of a protected group is a protected action." The service principal of a connection has no such reach, so SCIM cannot change `userName` or `emails` of a person with protected rights.
- Decision 22: "Account linking is a protected action too." The server refuses a link to a person with protected rights, so no SCIM request does this action. Such a person is no user of the connection, so decision 19 has no user to disable. An approval of these links would touch decision 19. That is the open question of `scim-links-to-protected-members`, for the owner.
- Decision 22: "A grant that makes a group protected while the group has members from the identity provider fails, unless the same request decides the trust of the group (decision 16)." The open change `refuse-protecting-grant-without-trust-decision` builds it. This change adds SCIM members to the members that it counts.
- Decision 22: "A change to a trusted identity provider, a claim mapping, an account matching rule or a SCIM token is a sensitive action on the installation. Each change raises an alert."
- Decision 22: "The server raises an alert before a SCIM token expires."
- Decision 24: "A guard keeps two working paths." SCIM writes to no break-glass account, and the store checks the two accounts again in each transaction that ends memberships.
- Conflict: yes, with decision 19, for (a) to (d). The owner decides. See "Open questions".

**ADR 376: SCIM comes in milestone 4** (owner-tagged decision 1; changed by none).

- Decision 1: "SCIM 2.0 provisioning is built in milestone 4, with the group mapping of ADR 332 and ADR 320 decision 13."
- Conflict: none.

**ADR 332: Group claims map by rule** (owner-tagged; changed by ADR 376).

- Decision 6: "The link names the provider and the claim value. It never names the group by name alone."
- Decision 7: "An explicit mapping links one claim value of one provider to one group."
- Decision 8: "A change to a rule or to an explicit mapping is a sensitive setting. It writes an audit entry and needs a fresh authentication (step-up)." ADR 385 decision 2 makes the step opt-in.
- Decision 9: "It uses the same mapping, as ADR 320 decision 13 says."
- Conflict: none.

**ADR 320: One sign-in path for every sign-in method** (owner-tagged decision 14; changed by ADR 332 and 372).

- Decision 13: "One function applies the group values (PM)." It also says: "It never makes a group."
- Decision 14: "The rules of ADR 70 apply as they are (owner, ADR 70)". So the rules of protected groups and of suspension hold for SCIM.
- Decision 15: "SCIM keeps the source `scim`, with the SCIM connection as its source ID."
- Conflict: none.

**ADR 306: Break-glass and the mass-suspension alert** (owner-tagged; changed by none).

- Decision 2: "Mass-suspension alert: 10 members or 20 percent in 15 minutes". This replaces the proposal of RFC 21 for the limits.
- Decision 3: "The server refuses only a change that leaves no enabled break-glass principal." SCIM is stricter: it writes to no break-glass account at all, as each sign-in.
- Conflict: none.

**ADR 69: Token lifetime and session defaults** (not owner-tagged; changed by ADR 297 in decision 4 only).

- Decision 5: "The warnings of ADR 53 decision 11 start 14 days and again 3 days before the expiry. Both are settings."
- Conflict: none. The earlier text of this change had one warning after 168 hours.

**ADR 385: A fresh step is opt-in** (owner-tagged decisions 1 to 3; changed by ADR 431 and 435). It changes ADR 227 decision 3, and ADR 227 is changed by ADR 301, 320, 339, 354, 373, 385, 390 and 435.

- Decision 2: "When the setting is off, the server asks a person for no fresh authentication."
- Effect: the changes of a connection need a fresh step only when `freshAuthEnabled` is on. The earlier text needed it always.
- Conflict: none.

**ADR 403: IP allowlists hold for every credential** (owner-tagged; changed by none).

- Decision 2: "They also include a SCIM token, a job token, a runner token and the bootstrap admin token."
- Conflict: none.

**ADR 362: Stable IDs** (owner-tagged; changed by ADR 363, 424 and 435).

- Effect: a mapping names the ID that the server gives to a SCIM group, and not its `displayName`.
- Conflict: none.

**ADR 215: The namespace is the tenant** (owner; changed by ADR 248 in decision 21 only).

- Decision 10: "A setting chooses the home of new principals, never a build flag."
- Effect: a connection has a home. Only the home `installation` exists until the setting exists.
- Conflict: none.

**ADR 276: Every error answer has a code** (owner; changed by none).

- Decision 1: "Each 4xx and 5xx answer of each HTTP adapter has a stable machine code."
- Effect: each SCIM error has the code of the catalog as the extra member `errorCode`, in the error form of RFC 7644 section 3.12.
- Conflict: none.

**Owner decision on groups with a data role** (13 Nov 2026, queue P21, item 19, #2924). Quoted in `openspec/changes/let-group-trust-identity-provider/proposal.md`: "(a) such a group is protected. Reason: write access to every state is the highest-impact power; cloud providers keep org-wide write roles out of automatic group sync. ADR 70 d13 (owner) read broadly; text waits."

- Effect: main does not count such a group as protected yet. Task 3.7 and part 4 wait for the change that does.
- Conflict: none after that change.

**ADR 52, 250 and 297.** ADR 52 defines the groups that a mapping names. ADR 250 needs independent layers, and "Layers" of the design lists them. ADR 297 says that a removal disables the person and keeps no session, and decision 10 of the design does this.

- Conflict: none.

**ADR 388: A service token ends when its maker loses the right** (owner-tagged decisions 1, 2 and 5; changed by none).

- Decision 1: "When the maker of a service token loses the last act-as path to the principal of the token, the server revokes the token."
- Decision 5: "A credential that must outlive a person uses a trust rule (owner, 2026-11-20)."
- Effect: the rule applies to a SCIM token with no exception. A connection can hold a token of a second maker.
- Conflict: none.

**ADR 397: Sign-in subjects never change** (owner-tagged decisions 1 to 4 and 6; changed by none).

- Decision 3: "An OAuth 2.0 provider uses `sub` only (owner, 2026-11-13)."
- This decision is about a plain OAuth 2.0 provider. For OpenID Connect, the code reads only `sub`. This change adds no other claim, so it does not support Entra ID.
- Conflict: none.

**ADR 53: The life cycle of an access token** (not owner-tagged; changed by ADR 69, 70, 212, 237, 354, 373 and 404).

- Effect: the kind `scim` follows the rules of the hash, the expiry, the warnings and the inactivity.
- Conflict: none.

**ADR 321: The sign-in methods** (decision 11 is a PM decision).

- Decision 11 holds back a sync of LDAP that finds many missing persons. SCIM differs: each SCIM request names one person, and a missing person is no request. So no bound applies.
- Conflict: none.

## Open questions

1. (Owner) ADR 70 decision 19 says that a termination applies at once, with no exception. May the server not apply it at once in these cases? The person then keeps the access, with no time limit, until a person acts.
   - (a) The person is the last site administrator, or the last lasting one. Main has this guard in code for each disable and removal, and no ADR states it.
   - (b) The person has protected rights and the server refused the link. The provider then has no user to deactivate. The notification goes out when the server refuses the link. Nothing tells a person when the provider removes the user later. The options A, B and C of `scim-links-to-protected-members` ask what comes later. Please answer both together.
   - (c) A linked person became a break-glass account or a temporary administrator.
   - (d) The connection is suspended after a restore. The server refuses each request and does not know which terminations it missed.

   In (a) and (c), a person can also dismiss the termination. In (d), a person can choose to keep a user that the provider did not name. The access then stays.

   Recommendation: yes for each. For (a), (b) and (c), one critical notification names the person. For (d), one names the connection. The protection is not complete: a stolen token can disable a person who got protected rights after the link. The answer goes into an ADR. Nobody builds parts 2 to 5 before it. Part 1 touches none of these cases.

Questions considered and answered. RFC 21 proposal P8 gives the design. The lead answered the questions that the RFC left open on 2026-12-22 and 2026-12-23.

- Does a SCIM group get grants of its own? No. ADR 376 decision 1 (owner) says that SCIM uses the group mapping.
- How does a SCIM user become the person who signs in? By `externalId`, which equals the subject of the paired sign-in provider.
- Does a burst of terminations answer 429? No. Each termination applies at once, and the count raises the alert.
- Can SCIM enable a person again? Only when the same connection disabled the person. It never enables a person that an administrator or another source disabled.
- What does a mapping of a SCIM group name? The ID that the server gives to the SCIM group. `displayName` can change, and `externalId` is optional for a group.
- Does the pairing need a decision for each account? No, for a person with no protected rights. The server refuses a person with protected rights.
- Which site administrator must stay? The guard of main decides, with its corrected count (lead, 2026-12-23). A break-glass account with a working passkey counts. A temporary administrator, or a break-glass account with no passkey, does not.
- Can a mass termination disable each ordinary site administrator? Yes, when a break-glass account is a site administrator. The terminations are real, and break-glass is the way back.
- Does an add to a protected group answer success? No. The SCIM error stays, and the server refuses the mapping earlier.
- Does a SCIM token outlive its maker? No.
- Does the change support Entra ID? No. See "Out of scope".
- Does the server refuse an attribute that it does not keep? No, when the attribute is in a schema of RFC 7643. RFC 21 proposed a refusal. Okta documents that each create has `password`, so a refusal stops each create.
- What happens when the namespace home exists? The change that adds `identity.principalHome` adds the connection of a namespace. The table has the column for the home now, and the service refuses each value other than the installation.
- Does the server need a SCIM module? No. RFC 21 recommends the standard library, because the clients use a small part.
- Is a `PATCH` partial? No. RFC 7644 section 3.5.2 says that a `PATCH` is atomic.
