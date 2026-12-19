---
version: 1
---

Issue: #3278.

## Why

Persona: a site administrator who turned `freshAuthEnabled` on, and each
person who then makes a change that needs a fresh step (a token, a grant, a
setting that reduces security, a passkey change).

The fresh step of the installation API reads the time of the sign-in
(`Session.AuthTime`) and no kind. So each sign-in counts as a fresh step:
a password alone of a person who has a passkey, a sign-in through a plain
OAuth 2.0 provider, and a sign-in through the trusted header of a proxy.
ADR 285 decision 21 and ADR 301 decisions 1 to 4 refuse each of these.

The path after this change:

1. A person signs in. The sign-in seals how and when the person
   authenticated in the access cookie (`freshKind`, `freshAt`). This is on
   main already.
2. The person sends a change that needs a fresh step, for example
   `POST /api/dustpan/v1/me/tokens`. The server reads the fresh fact of the
   access cookie, not the sign-in time, and checks that its kind counts for
   the sign-in method of the session.
3. Errors:
   - A step that counts for the person exists, but the fact is missing, old
     or of a kind that does not count: 403 `mfa.fresh-step-required` with
     `reauthenticate`, as today. The one command: the path in
     `reauthenticate`. For a person with a passkey who did not sign in
     through OIDC, SAML or CAS, that path is
     `/api/dustpan/v1/sign-in/passkey/begin` (ADR 301 decision 13: the
     refusal names the factor step).
   - The person has no step that counts (no factor, and a sign-in that gives
     none): 403 `mfa.fresh-step-required`, message "this change needs a fresh
     step with a factor, and this person has no factor; enroll a passkey with
     POST /api/dustpan/v1/me/passkeys/register/begin, then do the step".
   - An agent, or a provider that the server does not know: 403
     `mfa.fresh-step-required` with the message of a missing step.

## Evidence

- The check reads the sign-in time. Proof on main: `rg -n
  'sessionauth.Fresh\(h.signIn.sessions.Now\(\), caller.Match.Session.AuthTime'
  internal/api/server/freshness.go` gives one line in
  `checkSignInFreshness`.
- The fact is on main: `Caller.Fresh` (internal/sessionauth/sessionauth.go,
  struct `Caller`) and `ClaimsOf` (internal/sessionauth/freshfact.go) give
  `password` for a local or LDAP password, `passkey`, `sso` only when an
  OIDC provider gave `auth_time`, and no fact for plain OAuth 2.0, the dev
  sign-in and a renewal.
- Codex's pull request #5259 (destroy approvals) changes
  `internal/api/jobs` and `pkg/job`. (read only) `internal/api/jobs/approve.go`.
  This change does not touch those files.

## Fix boundary

- `internal/sessionauth/stepcheck.go` (new): the pure rule `CheckStep`.
- `internal/sessionkeysvc/keyring.go`: a stale ring reads the store again at
  the next seal or open, at most once each `KeyOnDemandReloadEvery` on the
  clock of the ring. `Run` reloads on the system clock, and the stale bound
  reads the clock of the ring; an e2e test that moves the shared clock 16
  minutes in one second made each seal and open fail with `ErrRingStale`
  until a real minute passed, so the fresh fact of each session was lost. A
  reload that fails changes nothing: the stale check still refuses.
- `e2e/passkeys_test.go`: after the enrollment, the password session cannot
  remove the passkey (403 with the passkey sign-in path); the person signs
  in with the passkey, then removes it.
- `internal/api/server/stepfacts.go` (new) and
  `internal/api/server/freshness.go`: the handler reads `Caller.Fresh` and the
  facts of the rule.
- The tests of `internal/api/server` and `internal/sessionauth`, and
  `pkg/freshstep/freshstep_test.go` (the list of call sites).
- `docs/guides/console-sign-in.md` and `docs/guides/trusted-header-sign-in.md`.

Out of scope: the issuer, profile, Pulumi and TFE adapters and the services
that read `sessionauth.SignIn` keep their check of the sign-in time. They stay
a second layer; this change makes the installation API the stricter layer.

## ADR check

- ADR 227 decision 1 (not owner-tagged): "A fresh authentication is a built-in
  MFA step (ADR 46) or a new authentication at the SSO identity provider
  (ADR 71). It is fresh when its age is not above the window." Changed by ADR
  301 (extends decision 1) and ADR 385. The change applies it.
- ADR 285 decision 21 (owner, through RFC 21 P7): "A password alone is never a
  fresh authentication when `mfa.requireForAll` is on, while an SSO provider
  exists, or when the person has a factor." Changed by ADR 297 (cookies, no
  change to this rule) and extended by ADR 320 decision 17 (owner): "LDAP is a
  password method". The change applies both.
- ADR 301 decisions 1 to 4 (owner): "For a person who signed in with a plain
  OAuth 2.0 provider or with the trusted header of a proxy, the fresh
  authentication of ADR 227 decision 1 is a passkey, a TOTP code or an SSH
  signature of that person." "OIDC keeps `max_age`, SAML keeps `ForceAuthn`,
  and CAS keeps `renew=true`." "A person of these methods who has enrolled no
  factor cannot do a step that needs a fresh authentication. The refusal is
  `403` with the error code `mfa.fresh-step-required`." No later ADR changes
  them. The change applies them. The server enrolls only passkeys today, so
  the factor lookup reads passkeys.
- ADR 354 (extends ADR 227): "an agent never has a fresh authentication." The
  change refuses each owner that is not a person.
- ADR 385 decisions 1 and 2 (owner, 2026-11-15): "When the setting is off, the
  server asks a person for no fresh authentication." The guard of the setting
  runs before this check and stays as it is; the steps of decision 5 keep
  their own rule.

No conflict with an owner-tagged decision.

## Open questions

Open questions: none.

Questions considered:

- Where does `mfa.requireForAll` come from? The installation has no such
  setting yet (`rg -n requireForAll pkg/setting` finds nothing), so its
  effective value is the default of `mfa.DefaultPolicy`, off. The code reads
  that default, so the setting changes the rule when it lands.
- What is an "SSO provider"? Each provider of the configuration (each is a
  redirect provider) and each enabled stored provider. LDAP is a password
  method (ADR 320 decision 17), not an SSO provider.
- What is a factor? A passkey. TOTP and the SSH factor have no route on the
  server yet; the lookup reads the passkeys of the person.
- A provider that the server does not know (deleted or renamed): no step.
