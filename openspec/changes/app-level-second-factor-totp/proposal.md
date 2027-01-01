---
version: 6
---

Issue: #728.

## Why

**Persona: developer.** A Developer signs in with a plain OAuth provider such as GitHub and then creates an access token for the Pulumi CLI and OpenTofu. The provider round trip proves only a live provider session, so token creation and secret reveal need a fresh step from an app-level TOTP or passkey factor.

The user path this change must make work:

1. **Docs page.** Read the sign-in and freshness docs page for plain OAuth limits and the recommended second factor
2. **Console.** Enroll a TOTP or passkey factor in the console with an enrollment code from the administrator
3. **API.** Do a fresh second-factor step-up through the API when token creation or secret reveal needs it
4. **CLI.** Create an access token and run the Pulumi CLI and OpenTofu with that token

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Token creation with an OAuth session past the freshness window and no fresh app-factor step fails | 403 with error code mfa.fresh-step-required that names the factor step, or for a person with no factor the enrollment page | `GET /api/dustpan/v1/me/factors` |
| First enrollment with a session alone and no enrollment code or email code fails | 403 with error code mfa.enrollment-required (NEW: no catalog code says that a first enrollment needs an enrollment code; mfa.fresh-step-required asks for a fresh step of a factor the person already has) with the enrollment page path | `POST /api/dustpan/v1/me/factors/totp/enroll` |
| Step-up with a wrong TOTP code fails | 400 with error code mfa.ceremony-failed and the retry stays inside the rate limit | `POST /api/dustpan/v1/me/factors/step-up` |

Evidence for the claims above:

- Plain OAuth providers return no auth_time and the pending sign-in request carries no max_age. Proof: internal/oauth/plain.go:162:// no max_age: a plain OAuth provider returns no auth_time to check it
- The server stores session rows with provider and auth_time for freshness checks. Proof: internal/store/sqlite/internal/db/queries.sql.go:2438:INSERT INTO sessions (id, principal_id, digest, provider, created_at_ms, last_seen_at_ms, auth_time_ms, source_ip, user_agent, generation)
- No server code path names select_account. Proof: rg -n -F --glob '!*_test.go' 'select_account' pkg internal cmd matches 0
- Main has passkey routes for a person. Proof: route GET /api/dustpan/v1/me/passkeys and POST /api/dustpan/v1/me/passkeys/register/begin in the route table

## What Changes

- New route `GET /api/dustpan/v1/me/factors` lists enrolled factors for the caller with action caller:read
- New route `POST /api/dustpan/v1/me/factors/totp/enroll` enrolls a TOTP factor with an enrollment code or a one-time email code with action caller:manage-sign-in
- New route `POST /api/dustpan/v1/me/factors/passkeys/enroll` enrolls a passkey factor with an enrollment code or a one-time email code with action caller:manage-sign-in
- New route `POST /api/dustpan/v1/me/factors/step-up` records a fresh second-factor step in one sign-in with action caller:manage-sign-in
- New route `DELETE /api/dustpan/v1/me/factors/{id}` removes a TOTP or passkey factor for the caller with action caller:manage-sign-in and needs a fresh step
- New routes `POST` and `GET /api/dustpan/v1/principals/{principal}/enrollment-codes` and `DELETE /api/dustpan/v1/principals/{principal}/enrollment-codes/{code}` issue, show and revoke a 128-bit single-use enrollment code with action principal:issue-enrollment-code. The setting `mfa.enrollmentCodeLife` sets its life
- Installation setting `require-second-factor-for-plain-oauth` off by default through `PATCH /api/dustpan/v1/settings` with action server:manage-sign-in
- First enrollment only with an administrator enrollment code or a one-time email code; existing /me/passkeys routes stay and share one code path
- Start state: after the mfa change, a local or LDAP person with a required factor and no factor enrolled gets no session, because `NeedsSecondFactor` in `internal/mfasvc/policy.go` fails closed and that includes a person inside `mfa.enrollmentGraceDays`. This change replaces that closed failure. After `mfa.enrollmentGraceDays` the person gets an enroll-only session (cookie restriction `enroll-only`) that can only enroll a factor, read the session, refresh and sign out. Inside the grace the person gets a session from the password alone, which is not a fresh authentication (ADR 285 decision 21)

Out of scope:

- Changes to OIDC max_age, SAML ForceAuthn and CAS renew behavior
- The factor store, admin reset and recovery-code rotation paths, owned by the mfa change
- The zero-window behavior, owned by the fresh-authentication-window-0-turns change
- Trusted-header proxy allowlist management, owned by the sign-in-methods change
- The gate rule `NeedsSecondFactor`, the three `mfa.*` settings and the pending sign-in, owned by the mfa change
- Signed-request recovery, and the issue of an enrollment code by a temporary administrator of a recovery with no fresh step (ADR 372 decision 6), owned by the signed-request-recovery change

Depends on:

- mfa
- sign-in-methods
- fresh-authentication-window-0-turns

## Usability

Where the path still costs the person time or surprises them:

- A person with no factor meets a refusal that names the enrollment page, not a bare 403.
- Enrollment shows a TOTP secret one time; a lost secret needs the administrator enrollment code path.
- The console offers passkey and TOTP first and keeps SSH signature as fallback only.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Main tests that a second factor accepts no user verification in the WebAuthn adapter. (`pkg/mfa/gowebauthn/gowebauthn_test.go:375 (TestSecondFactorAcceptsNoUserVerification)`)
- Main tests that WebAuthn gates use the resolved source address. (`pkg/dustpan/passkey_source_test.go:104 (TestWebauthnGatesUseTheResolvedSourceAddress)`)
- Main tests the freshness hook for token creation. (`pkg/accesstoken/accesstoken_test.go:780 (TestFreshnessHook)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 17: Every feature has a REST API, authorization and policy** (not owner-tagged).

- Decisions that apply: the ADR as a whole.
- Changed by: ADR 30 changes; ADR 210 extends; ADR 222 changes; ADR 224 changes; ADR 266 extends; ADR 305 extends; ADR 326 extends. Chain to the end: ADR 30, ADR 210, ADR 222, ADR 224, ADR 266, ADR 305, ADR 326, ADR 35, ADR 38, ADR 39, ADR 41, ADR 42, ADR 151, ADR 218, ADR 248, ADR 281, ADR 247, ADR 286, ADR 335, ADR 351, ADR 354, ADR 241, ADR 313, ADR 317, ADR 342, ADR 353, ADR 272, ADR 48, ADR 70, ADR 212, ADR 237, ADR 238, ADR 245, ADR 60, ADR 103, ADR 146, ADR 240, ADR 352, ADR 253, ADR 154, ADR 217, ADR 220.
- Current rule: this ADR, with ADR 30, 210, 222, 224, 266, 305, 326.
- Quote: "A REST API for every feature."
- Effect: Enrollment, list, step-up, removal and the settings each get a documented REST API with a declared action and object.
- Conflict: none.

**ADR 56: MFA freshness for token creation and secret reveal** (not owner-tagged).

- Decisions that apply: 1 (extended), 4 (changed), 5 (extended), 6 (current).
- Changed by: ADR 69 extends; ADR 70 changes decisions 3 and 4; ADR 71 extends; ADR 212 extends decision 1; ADR 222 supersedes decisions 2 and 3; ADR 227 changes decision 4; ADR 227 supersedes decisions 2 and 3; ADR 301 extends decision 5. Chain to the end: ADR 69, ADR 70, ADR 71, ADR 212, ADR 222, ADR 227, ADR 301, ADR 297, ADR 142, ADR 210, ADR 216, ADR 245, ADR 306, ADR 320, ADR 321, ADR 332, ADR 354, ADR 369, ADR 232, ADR 235, ADR 365, ADR 286, ADR 335, ADR 351, ADR 339, ADR 333, ADR 149, ADR 247, ADR 273, ADR 295, ADR 370, ADR 288.
- Current rule: this ADR, with ADR 69, 70, 71, 212, 222, 227, 301.
- Quote: "A freshness window. Token creation and secret reveal need an MFA step that is younger than the freshness window."
- Effect: The app factor counts as a step younger than the window of decision 1; decision 4 as changed by ADR 70 governs the zero window; decision 5 limits the rule to MFA on; decision 6 gives each setting a REST API.
- Conflict: none.

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (not owner-tagged).

- Decisions that apply: 11 (changed).
- Changed by: ADR 142 changes decision 26; ADR 142 extends decision 13; ADR 210 changes; ADR 216 changes decisions 11, 23, 24 and 28; ADR 222 extends decisions 16, 17 and 23; ADR 227 extends decisions 16, 17 and 23; ADR 245 changes decisions 26 and 27; ADR 306 changes decisions 24, 25 and 26; ADR 306 extends decision 21; ADR 320 extends decision 12; ADR 321 extends decision 19; ADR 332 extends decisions 12, 14, 16 and 22; ADR 354 changes decision 13; ADR 369 changes decision 9. Chain to the end: ADR 142, ADR 210, ADR 216, ADR 222, ADR 227, ADR 245, ADR 306, ADR 320, ADR 321, ADR 332, ADR 354, ADR 369, ADR 149, ADR 297, ADR 247, ADR 286, ADR 273, ADR 335, ADR 351, ADR 301, ADR 339, ADR 295, ADR 370, ADR 333.
- Current rule: this ADR, with ADR 142, 210, 216, 222, 227, 245, 306, 320, 321, 332, 354, 369.
- Quote: "`server:manage-sign-in` gates the sign-in settings."
- Effect: The installation setting uses the sign-in settings action, and the enrollment codes have their own action principal:issue-enrollment-code (ADR 301 decision 14); per-person factor routes use a self action on the caller.
- Conflict: none.

**ADR 285: Local users sign in with a password and with a passkey** (owner-tagged: decisions 1 and 21; the ADR is decided by the project owner).

- Decisions that apply: 21.
- Changed by: ADR 297 changes decisions 5, 17, 19, 20 and 21; ADR 301 extends decision 1; ADR 312 changes decision 29; ADR 320 extends decision 21; ADR 333 changes decision 16 and extends decisions 20 and 23; ADR 372 changes decision 17.
- Current rule: this ADR, with ADR 297, 320.
- Quote (decision 21): "A person with no factor receives a session that can only enroll a factor and sign out, after the grace of `mfa.enrollmentGraceDays`."
- Quote (decision 21): "A password alone is never a fresh authentication when `mfa.requireForAll` is on, while an SSO provider exists, or when the person has a factor."
- Effect: The mfa change gives such a person no session at all. This change adds the enroll-only session after the grace and keeps the password-only session inside the grace.
- Conflict: none.

**ADR 297: Console sessions are sealed cookies, not stored sessions** (not owner-tagged).

- Decisions that apply: the change of ADR 285 decision 21.
- Quote: "An enroll-only session is a claim of the cookies."
- Quote: "A cookie with the restriction `enroll-only` authenticates only the routes that enroll a factor, read the session, refresh and sign out. Each other route answers `403` with the error code `mfa.enrollment-required`."
- Quote: "The enrollment of a factor bumps the generation (decision 12) and sets new cookies with no restriction, with the same sign-in ID and thumbprint."
- Effect: The restriction is a cookie claim (`RestrictionEnrollOnly` at pkg/session/cookie.go:220 on main). This change issues it and ends it at the first enrollment.
- Conflict: none.

**ADR 301: A passkey, TOTP or SSH signature gives the fresh step to a person who signed in with OAuth or a trusted header** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current), 3 (current), 4 (current), 5 (current), 6 (current), 8 (current), 11 (current), 12 (current), 13 (current), 14 (current), 15 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "A factor of OpenDustpan gives the fresh step (owner)."
- Quote: "No factor, no fresh step (owner)."
- Quote: "One code path."
- Quote: "The step belongs to one sign-in (PM)."
- Quote: "Only when MFA is on (PM)."
- Quote: "The refusal names the factor step (PM)."
- Effect: This change builds only the owner-decided factor flow for plain OAuth and trusted-header persons with one code path, first enrollment with an independent proof, refusal with no factor when MFA is on, and the step bound to one sign-in.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Does step-up happen at sign-in or later? Later. ADR 301 decisions 1, 3 and 4 keep sign-in without a second factor and add the fresh step later from an app factor.
- Does this reuse the local-user MFA code and need a new WebAuthn library? Yes. ADR 301 decision 5 says the passkey and TOTP code is the code of the local-user MFA. No new dependency.
- Is an RFC needed before code for storage and library choices? No. ADR 301 decisions 5, 6, 14 and 15 already decide one code path and the enrollment proof.
- Who issues the enroll-only session? This change, after the mfa change. The mfa change keeps `NeedsSecondFactor` closed and says that the enroll-only session belongs here.
- What does the grace do? Inside `mfa.enrollmentGraceDays` a person with no factor gets a session from the password alone. After it, the person gets the enroll-only session (RFC 21: the grace counts "days after the setting changes").
- Does the enroll-only session replace the first-enrollment proof? No. The enroll-only session lets the person reach the enroll routes, and the first enrollment still needs an enrollment code or a one-time email code (ADR 301 decision 14).
- Where does the trusted-header factor requirement live? Here. The sign-in-methods change owns the proxy allowlist.
- Who owns admin reset, recovery codes and the zero window? The mfa change and the fresh-authentication-window-0-turns change.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
