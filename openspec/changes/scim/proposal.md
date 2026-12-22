Issue: #4129. Related issues: #2895, #614, #621, #632, #616, #617. Roadmap: `docs/roadmap.md:153` (SCIM).

## Why

**Persona: site administrator.** As a site administrator I want my identity provider to add and remove people and teams, so that each person has only the access they need. Today I create principals and groups by hand. A person who leaves the company keeps the access tokens until I act.

The user path that this change must make work:

1. **API.** The site administrator makes a SCIM connection for one sign-in provider. The answer shows the base URL and the token once.
2. **Identity provider.** The administrator enters both values. The identity provider creates users and groups.
3. **API.** The administrator maps a SCIM group to a group of OpenDustpan. The members of the SCIM group join the group.
4. **CLI.** A person signs in through the same provider and makes an access token. Then `pulumi up` and `tofu apply` work with the grants of the group.
5. **Identity provider.** The provider deactivates the person. The next CLI command answers 401.
6. **Docs page.** The page `docs/guides/scim.md` covers steps 1 to 5 for Microsoft Entra ID and Okta.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A CLI command with a token of a removed person | 401 from the server | `GET /api/server/principals/{id}` shows who disabled the person |
| A SCIM request with no token, a wrong token or an expired token | 401 in the SCIM error form | `POST /api/server/scim-connections/{id}/tokens` (NEW route) |
| A SCIM request after a person revoked the grant of the connection | 403 in the SCIM error form | `GET /api/server/scim-connections/{id}` (NEW route) shows the principal and its grant |
| A create that repeats an `externalId` or a `userName` | 409 `uniqueness` | `GET /scim/v2/{connectionID}/Users?filter=externalId eq "<value>"` (NEW route) |
| A write to a break-glass account or a temporary administrator | 403 in the SCIM error form | the message says to exclude the person from the provisioning |
| A member of a SCIM group does not join a protected group | The SCIM request works. The audit entry names the group and the rule | `PUT /api/server/groups/{id}/trust` |

## What changes

- A SCIM connection, with its routes under `/api/server/scim-connections`: create, list, read, change, delete, and the create and revoke of a token.
- The SCIM 2.0 routes under `/scim/v2/{connectionID}`: `/ServiceProviderConfig`, `/ResourceTypes`, `/Schemas`, `/Users` and `/Groups`.
- A provisioning port with a conformance suite, and one service that owns the writes.
- A termination: `active: false` or `DELETE` disables the person at once and ends the console sessions. The access tokens stay and do not work.
- The installation setting `identity.revokeTokensOnRemoval`, off by default. When it is on, a termination revokes the access tokens too.
- The members of a SCIM group feed the group mapping. A SCIM group gives no right by itself.
- An alert for each change of a connection or a token, and a warning 14 days and 3 days before a token expires.

Out of scope:

- Bulk, sort, `/Me`, `/Search`, passwords and the Events extension. `/ServiceProviderConfig` says so.
- A connection of a namespace. Main has no setting `identity.principalHome`. See "Open questions".
- The pattern rules of a group mapping (ADR 332 decision 6). They come with the change that adds them for each provider. This change uses explicit mappings (ADR 332 decision 7).
- Console views. The console lives in its own repository.

Depends on: nothing that is not on main.

## Usability

- The administrator copies two values into the identity provider. The answer gives the full base URL.
- A termination cannot be previewed, because the identity provider decides it. An enable by an administrator brings the person back with the same tokens and grants, unless the setting revoked the tokens. The docs page says so.
- The identity provider shows only the SCIM error. So each error text names the cause in one sentence.

## What main already does

Each fact names its file, line and function on main (39dae46c). The change specifies only the difference.

- Principals have the source `scim`. (`pkg/principal/principal.go (SourceSCIM)`)
- A membership can have the source `scim` with the SCIM connection as its source ID. (`pkg/principal/groupmapping.go:139 (GroupMapping)`)
- One function applies the group values of a source. It handles protected groups, closed groups, trust, full sync, suspension and pins. (`internal/store/groupclaims/groupclaims.go:254 (Applier.ApplyGroupClaims)`)
- The removal alert has the source kind `scim-token`. (`pkg/principal/removal.go:31 (RemovalSourceSCIMToken)`)
- The removal alert counts members of each source. (`internal/removalalertsvc/removalalertsvc.go:134 (Service.Record)`)
- The disable of a principal refuses the last enabled break-glass account in the transaction of the write. (`pkg/principal/service.go:482 (Service.DisablePrincipal)`)
- A sign-in refuses a break-glass account, a temporary administrator and a principal that is not a person. (`pkg/principal/service.go:829 (Service.SignInPrincipal)`)
- Main has no SCIM route, no port and no token of the kind `scim`. Proof: `rg -n 'KindSCIM|/scim/' pkg internal --glob '*.go'` gives no line.
- Main has no setting that revokes tokens on a removal. Proof: `rg -n -i 'tokensOnRemoval|removalRevok' pkg internal docs/guides` gives no line.

## ADR check

**ADR 55: Sign-in and provisioning methods in milestone 4** (not owner-tagged; changed by ADR 70, 285, 297, 301, 320, 321 and 403; the current rule is this ADR with those).

- Decision 2: "SCIM implements a provisioning port."
- Decision 4: "Its groups and memberships are the groups of ADR 52." ADR 376 decision 1 says how: with the group mapping of ADR 332. The identity provider names the members, and the mapping names the group of ADR 52 that they join.
- Decision 9: "A removal disables, and revocation is opt-in." ADR 297 changes it: the server disables the person and keeps no session.
- Conflict: none.

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (not owner-tagged; changed by ADR 142, 210, 216, 222, 227, 245, 306, 320, 321, 332, 354 and 369).

- Decision 14: "The identity provider cannot add a member to a protected group."
- Decision 18: "One rule for SCIM and for sign-in claims."
- Decision 19: "A termination applies at once."
- Decision 20: "A removal from a protected group suspends the membership."
- Decision 21: "Mass suspensions raise an alert." The alert never stops a removal, so this change has no limit on terminations. The limits of the alert are those of ADR 306 decision 2.
- Decision 22: "The server never links a federated sign-in to an account by an attribute that can change." The key of the pairing is the `externalId`, never `userName` or an email.
- Decision 22: "A change to an identifying attribute of a member of a protected group is a protected action." The service principal of a connection has no such reach, so SCIM cannot change `userName` or `emails` of a member of a protected group.
- Decision 22: "A change to a trusted identity provider, a claim mapping, an account matching rule or a SCIM token is a sensitive action on the installation. Each change raises an alert."
- Decision 22: "The server raises an alert before a SCIM token expires."
- Conflict: none.

**ADR 376: SCIM comes in milestone 4** (owner-tagged decision 1; changed by none).

- Decision 1: "SCIM 2.0 provisioning is built in milestone 4, with the group mapping of ADR 332 and ADR 320 decision 13."
- Conflict: none.

**ADR 332: Group claims map by rule** (owner-tagged; changed by ADR 376).

- Decision 6: "The link names the provider and the claim value. It never names the group by name alone."
- Decision 7: "An explicit mapping links one claim value of one provider to one group."
- Decision 8: "A change to a rule or to an explicit mapping is a sensitive setting."
- Decision 9: "It uses the same mapping, as ADR 320 decision 13 says."
- Conflict: none.

**ADR 320: One sign-in path for every sign-in method** (owner-tagged decision 14; changed by ADR 332 and 372).

- Decision 13: "One function applies the group values (PM)." It also says: "It never makes a group."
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

- Effect: the routes under `/api/server` answer codes of the catalog. The routes under `/scim/v2` answer the error form of RFC 7644 section 3.12, because the clients read only that form.
- Conflict: none.

## Open questions

none

Questions considered and answered. RFC 21 proposal P8 gives the design. The lead answered the first four on 2026-12-22.

- Does a SCIM group get grants of its own? No. ADR 376 decision 1 (owner) says that SCIM uses the group mapping.
- How does a SCIM user become the person who signs in? By `externalId`, which equals the subject of the paired sign-in provider.
- Does a burst of terminations answer 429? No. Each termination applies at once, and the count raises the alert.
- Can SCIM enable a person again? Only when the same connection disabled the person. It never enables a person that an administrator or another source disabled.
- What does a mapping of a SCIM group name? The ID that the server gives to the SCIM group. `displayName` can change, and `externalId` is optional for a group.
- Does the pairing need a decision for each account? No. The administrator decides it when they make the connection. The pairing adds no way to sign in: it lets the connection disable the person and feed the mapped groups.
- What happens when the namespace home exists? The change that adds `identity.principalHome` adds the connection of a namespace. The table has the column for the home now, and the service refuses each value other than the installation.
- Does the server need a SCIM module? No. RFC 21 recommends the standard library, because the clients use a small part.
- Is a `PATCH` partial? No. RFC 7644 section 3.5.2 says that a `PATCH` is atomic.
