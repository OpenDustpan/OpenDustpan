---
version: 7
---

Issue: #624, #628.

## Why

**Persona: site administrator.** As a site administrator I keep last-resort access safe when the identity provider is lost, so I need break-glass sign-in to need a typed reason, raise an alert, end at a time limit that I can set, record each request of the session, and remind me to test each account every 30 days.

The user path this change must make work:

1. **Docs page.** Site administrator opens the docs page for break-glass sign-in and starts a sign-in with a typed reason.
2. **API.** The passkey sign-in route receives the reason. The server checks the passkey assertion first. Only a valid assertion leads to the reason check, the alert audit entry in the sign-in transaction, a session with a time limit from the setting, and then a WARN log line.
3. **API.** Each request of the session writes an audit entry that names the session ID and the reason. The sign-out is exempt from the 503 rule.
4. **API.** The administrator reads `GET /api/dustpan/v1/break-glass/accounts`. Each account shows its last test, the time at which the next test is due, and a flag when it is due. The list shows the effective test period.
5. **Console.** A follow-up in the repository OpenDustpan/console shows a banner for the flag with a link to the docs page. This change does not build it.
6. **E2e.** The step `TestBreakGlassPasskey` signs in a break-glass account through `POST /api/dustpan/v1/sign-in/passkey/finish` with a passkey credential and a typed reason, and reads the test state from the list.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Break-glass sign-in with no typed reason, or a reason that is too long or holds a control character. | 400: A break-glass sign-in needs a reason of 1 to 500 characters with no control character. | `POST /api/dustpan/v1/sign-in/passkey/finish` |
| Request with an expired break-glass session. | 401 with the code `session.ended-by-time`, as for each session that ended only by time. The guide of the break-glass accounts names the limit. | `POST /api/dustpan/v1/sign-in/passkey/begin` |
| Break-glass sign-in started at the identity provider. | 403: A break-glass sign-in uses a passkey or a hardware key, not the identity provider. | `POST /api/dustpan/v1/sign-in/passkey/begin` |
| The audit write of a request of the session fails. | 503 with the code `break-glass.request-unrecorded`: The server could not write the audit entry of this request of the break-glass session, so it did no work. Send the request again. | The same request, after the `Retry-After` time |

Evidence for the claims above:

- ADR 70 decision 26 says: "The server reminds the administrators to test each account every 30 days. A test is a real sign-in [...] The period is a setting of at most 45 days." The owner comment on issue 628 (2026-10-15) replaces the 90 days of the issue text with this rule. Proof: docs/adr/0070-act-as-reach-idp-groups-and-break-glass.md
- ADR 70 decision 26 says each break-glass sign-in needs a typed reason, raises an alert, and the audit log records each action of the session. The pack does not state the time limit value. Proof: docs/adr/0070-act-as-reach-idp-groups-and-break-glass.md
- The principals API file exists and is where issue 628 asks for the new field. Proof: internal/api/server/principals.go
- The session package exists and is where issue 624 asks for the time limit. Proof: pkg/session
- The passkey sign-in routes exist in the API and are the sign-in path of a break-glass account. Proof: coverage gap list: POST /api/dustpan/v1/sign-in/passkey/begin and POST /api/dustpan/v1/sign-in/passkey/finish

## What Changes

- A break-glass sign-in without a typed reason is refused. The reason has 1 to 500 characters. Any Unicode control character, DEL and any line or paragraph separator is refused.
- The server checks the passkey assertion before it reads the reason. A failed assertion writes no alert entry and gives no session.
- A sign-in writes the alert audit entry and the break-glass.used notification in the sign-in transaction. If the audit write fails, the sign-in fails and no session exists. The server writes the WARN line after the commit, with CR and LF removed.
- The session limit is the setting `session.breakGlassMaxLength` (on main). Main keeps stored sessions, so the stored session holds the reason of the sign-in.
- Each request of the session writes an audit entry with the session ID and the reason. If that write fails, the request fails with 503 and does no work. The sign-out `POST /api/server/sign-out` is exempt, so a person can always end a session. Main has no other route that ends one session.
- The last test is the last sign-in of the account, which the session create writes in its own transaction. A refused sign-in is not a test. An account that never signed in is due one test period after its creation.
- The test period is the setting `principal.breakGlassTestPeriod`: 30 days by default, 24 hours to 45 days.
- The list of the break-glass accounts shows the last test, the due time and a due flag for each account, and the effective period. These are new fields, so no client breaks.
- A new store port reads the last sign-ins, with a conformance suite that both adapters run. The reason of the session needs a column of the sessions table: the change edits the baseline of each dialect in place and updates the table list.
- A console banner for the flag is a follow-up in the repository OpenDustpan/console.
- A site administrator ends a session early with the session generation of the principal. The session check at each request reads the generation.
- A break-glass sign-in started at the identity provider is refused.

Out of scope:

- Two working break-glass paths and the disable guard (item keep-two-working-break-glass)
- The generic settings API itself (item add-one-generic-settings-api)
- Host recovery and temporary administrators
- The review workflow of a break-glass use beyond the audit entries that feed it
- The notification channel by email

Depends on:

- keep-two-working-break-glass
- add-one-generic-settings-api

## Usability

Where the path still costs the person time or surprises them:

- A refused reason says what to type and the limits.
- An expired session answers 401 with the code `session.ended-by-time`. A session with another cause to end answers `auth.unauthenticated`. The guide says why it ended and that the person signs in again with a reason.
- The stale banner links to the docs page of the test sign-in, so the check costs one sign-in.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Main has the sign-in error code sign-in.failed. (`internal/errcode/catalog_signin.go:8 (sign-in.failed)`)
- Main has the sign-in error code sign-in.unavailable. (`internal/errcode/catalog_signin.go:11 (sign-in.unavailable)`)
- Main has a test that the inactivity sweep never disables break-glass. (`pkg/accesstoken/accesstoken_test.go:1270 (func TestSweepNeverDisablesBreakGlass)`)
- Main has the audit error code audit.reason-invalid. (`internal/errcode/catalog_audit.go:17 (audit.reason-invalid)`)

## Owner decisions that apply

The project owner approved these decisions on 13 Nov 2026 ("these are all approved as written"). They bind this change. Each is quoted as written.

- **Owner decision, 13 Nov 2026 (queue P19)**, Item 17: the break-glass floor: "the PM reading in build. Disable, delete and sweep stop at the last enabled account (ADR 306 d3); every other change keeps the two-working-paths floor (ADR 70 d24); first setup needs two. Reason: the stricter floor wherever the newer owner text is silent; owner ADRs 70 and 306 both kept."

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (not owner-tagged).

- Decisions that apply: 25 (changed), 26 (changed).
- Changed by: ADR 142 changes decision 26; ADR 142 extends decision 13; ADR 210 changes; ADR 216 changes decisions 11, 23, 24 and 28; ADR 222 extends decisions 16, 17 and 23; ADR 227 extends decisions 16, 17 and 23; ADR 245 changes decisions 26 and 27; ADR 306 changes decisions 24, 25 and 26; ADR 306 extends decision 21; ADR 320 extends decision 12; ADR 321 extends decision 19; ADR 332 extends decisions 12, 14, 16 and 22; ADR 354 changes decision 13; ADR 369 changes decision 9. Chain to the end: ADR 142, ADR 210, ADR 216, ADR 222, ADR 227, ADR 245, ADR 306, ADR 320, ADR 321, ADR 332, ADR 354, ADR 369, ADR 149, ADR 297, ADR 247, ADR 286, ADR 273, ADR 335, ADR 351, ADR 301, ADR 339, ADR 295, ADR 370, ADR 333.
- Current rule: this ADR, with ADR 142, 210, 216, 222, 227, 245, 306, 320, 321, 332, 354, 369.
- Quote: "Break-glass accounts are accounts of last resort."
- Quote: "The server records each use. Each break-glass sign-in needs a reason that the person types. It raises an alert."
- Effect: Follows the typed reason, the alert and the audit of each action. The session ends by denial at the limit, and the limit is a setting. This change adds no path to disable or delete an account.
- Conflict: none.

**ADR 142: A second-person review of each break-glass by the next business day** (not owner-tagged).

- Decisions that apply: 1 (changed), 3 (changed).
- Changed by: ADR 149 extends decisions 12 and 15; ADR 210 changes; ADR 222 changes decision 9; ADR 227 changes decision 9; ADR 297 changes decisions 1, 3 and 9. Chain to the end: ADR 149, ADR 210, ADR 222, ADR 227, ADR 297, ADR 247, ADR 286, ADR 335, ADR 351, ADR 354, ADR 301, ADR 320, ADR 339, ADR 333, ADR 332.
- Current rule: this ADR, with ADR 149, 210, 222, 227, 297.
- Quote: "A review opens at the use."
- Effect: The review opens from the sign-in notification, written in the sign-in transaction. This change adds the session ID and the per-request audit entries that the review covers.
- Conflict: none.

**ADR 306: Break-glass: the session limit, the mass-suspension alert and the disable rules** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current), 6 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "each disable or delete by the sweep writes an audit record."
- Effect: No change to the words. This change adds no disable, delete or sweep path.
- Conflict: none.

**ADR 297: Console sessions are sealed cookies, not stored sessions** (owner-tagged (all decisions)).

- Decisions that apply: 20 (current).
- Changed by: ADR 301 extends decision 1; ADR 333 extends decision 4. Chain to the end: ADR 301, ADR 333.
- Current rule: this ADR, with ADR 301, 333.
- Quote: "Sign-in paths."
- Effect: Main keeps stored sessions and has not built the sealed cookies yet. This change follows main: the stored session holds the reason. When the sealed cookies land, the claims of the cookie carry the reason, as decision 4 of ADR 297 names the sign-in ID for an `account-session` use.
- Conflict: none.

**ADR 332: SAML starts at the service provider, and group claims map by rule** (owner-tagged (all decisions)).

- Decisions that apply: 5 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "IdP-started SAML is never a fresh sign-in (owner, 2026-11-07)."
- Effect: A sign-in at the identity provider never gives a break-glass session.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Does a break-glass sign-in need a typed reason, an alert and per-request audit? Yes. ADR 70 decision 26 requires them. ADR 142 decision 1 uses the session ID for the review.
- Does the last test need a new column? No. The column `principals.last_sign_in_at_ms` holds the last sign-in, and only a sign-in with a session writes it. The reason of a session needs a column: the baseline of each dialect is edited in place until the first tag (ADR 322).
- Does this change keep the floor of two working paths? Yes. Owner decision, 13 Nov 2026 (queue P19): every change other than disable, delete and sweep keeps the floor. This change adds no way to disable or delete an account.
- Where does the session limit value come from? A setting in the generic settings API, with the range, the default and the shorter-of rule of the temporary administrator session limit. The effective value shows in the API.
- How does the session end at the limit? Main ends a break-glass session at `session.breakGlassMaxLength` from the sign-in. Early end uses the session generation.
- Can the 503 rule trap a session? No. The sign-out is exempt. The end by an administrator is a request of the administrator, not of the session. The end of a session writes its own entry in its transaction, so a database that refuses every write also refuses the end, and it refuses all other work too.
- What if the alert audit write fails? The sign-in fails closed with no session, because the audit entry is the alert record.
- What if the process stops between the commit and the WARN line? The audit entry exists and is the alert of record. The WARN line can be lost.
- Can a wrong passkey assertion with a valid reason cause an alert? No. The assertion is checked first.
- Which test period? ADR 70 decision 26: every 30 days, a setting of at most 45 days (owner comment on issue 628, 2026-10-15).
- Where does the test state show? On the list of the break-glass accounts, the API of these accounts. The generic principal response stays as it is.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
