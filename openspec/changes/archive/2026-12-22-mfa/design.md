## Context

Built-in MFA for local and LDAP sign-in, no step for SSO, fresh-step checks for tokens and reveal.

## Decisions

1. **Service-owned MFA gate.** The sign-in service issues a session only after a valid second factor.
2. **Cookie-bound freshness.** The fresh step lives in the sealed access cookie of the sign-in that did it.
3. **One route for each factor.** The second factor goes to POST /api/dustpan/v1/sign-in/second-factor with a `method` field (`totp`, `recovery-code`, `passkey`), next to the password route (POST /api/dustpan/v1/sign-in/password). The password route answers 202 with the pending cookie when require MFA is on, and 204 with the session cookie as before when it is off. A passkey needs two calls: POST /api/dustpan/v1/sign-in/second-factor/passkey-options returns the options, and `method` `passkey` takes the response. The options have their own route because one route with a 204 and a typed 200 has no valid API description.
4. **One count for each person, for every factor.** Each attempt adds 1 to the count of the person in the scope `authgate.ScopeFactor` before the gate checks the factor. Ten attempts with no session lock every factor of the person for 30 minutes (`authgate.FactorRule`, ADR 285 decision 14). Of attempts at the same time, no more than 10 reach a compare. A new pending sign-in or a copy of the cookie does not reset the count: only a session clears it, after its commit. The gate uses the step-up TOTP port only for the single-use rule of the time step (`AcceptSignInStep`), which touches no step-up counter, so a step-up lockout never blocks a sign-in. The gate does not call `FailSignInStep`: a second lock with other numbers would lock a person out earlier than the decision says.
5. **The stores come from the change `mfa-store`.** The adapters of `mfa.RecoveryCodeStore` and `stepup.TOTPStore`, their conformance suites and the backup rules are on main. The routes that enroll a TOTP factor and issue recovery codes belong to app-level-second-factor-totp, which depends on this change. The e2e step uses a registered passkey as the second factor, because the passkey routes exist on main.
6. **SSO is not changed.** The refusal for a password next to an identity provider stays as on main. Built-in MFA adds no step for SSO.
7. **The policy is three installation settings.** `mfa.Policy` (`pkg/mfa/mfa.go:343`) has no store on main, and no code reads it. This change stores the field Enabled as `mfa.enabled`, the field RequireForAll as `mfa.requireForAll` and the field EnrollmentGraceDays as `mfa.enrollmentGraceDays` (whole days, default 0, at most 14), with the settings resource of `pkg/setting`. All are off or 0 by default. The sign-in and the freshness checks read them through the port `mfa.PolicySource`. A weaker change needs a fresh step where the installation asks for one (`freshAuthEnabled` on). The other fields of `mfa.Policy` stay at their defaults and are not stored here. Until a change adds the session that only lets a person enroll a factor, the check of `mfa.requireForAll` refuses `true`, in the API and at the start: the value would lock out each person with no factor. That change removes the check.
8. **The gate rule follows ADR 285 decisions 20 and 21.** With `mfa.enabled` on, a correct password makes a pending sign-in and no session when the person has a factor, when `mfa.requireForAll` is on, or when an SSO provider exists and `signIn.localPassword.enabled` is on. The value of `mfa.requireForAll` does not decide the first and the third case. With `mfa.enabled` off, a password sign-in needs no second factor. A person with no factor and a required factor gets no session from this change; the enroll-only session belongs to app-level-second-factor-totp.
9. **The second-factor time is the fresh fact of the access cookie.** Main seals the kind and the time of the last fresh authentication in the access cookie (`session.FreshMFA`, `sessionauth.SignInPasswordMFA`). The second-factor route issues that cookie. This change adds no time field to the session.
10. **The pending sign-in is only a sealed cookie.** The owner decided this in ADR 297 ("No table holds the state of a sign-in"), and it replaces the stored row of ADR 285 decision 20. The cookie `__Host-dustpan_pending` is sealed (`session.StateSealer`) and names the person, the provider, the time of the password and the session generation that the password check read. A reset, a password change or a disable after the password changes the generation, so the second factor then gives no session. The gate compares the generation before it spends a recovery code, and the store compares it again in the transaction of the session. The cost that the owner accepted: a copy of the cookie works until its end after 5 minutes, but each use needs another good factor. ADR 297 decision 6 also binds the cookie to the refresh key of the browser. No sign-in on main has that key yet, so the change that adds the refresh key adds the binding here too.
11. **A factor that stopped working still counts as a factor.** A suspended passkey and a disabled TOTP factor make the sign-in ask for a second factor. If they did not, a person who can suspend a factor could turn the sign-in into a password only.
12. **A person who knows the password can lock the factors.** Ten wrong attempts lock them for 30 minutes, and the person can do it again. ADR 285 decision 14 accepts this. The ways out are a passkey sign-in, which reads no lock, and an unlock by an administrator. The lock writes an audit entry and an alert that says to change the password. The alert names the person and the administrators as recipients. The server delivers it to the administrators only, because the delivery of a notification to one person is not on main yet.
13. **A locked attempt spends nothing.** The gate counts and reads the lock before it checks the factor, so a good recovery code is not spent under a lock.
14. **`mfa.requireForAll` needs `mfa.enabled`.** While built-in MFA is off, `mfa.requireForAll` asks for nothing, at the sign-in and at the fresh step. If it asked, a person with no factor could not enroll the first one.
15. **A server that cannot keep a factor refuses the password.** With the settings and no store for the factors, `mfasvc.ClosedGate` refuses each password with 503 while `mfa.enabled` is on. The server never ignores a setting that it cannot apply.
16. **A change of the sign-in settings does not end a pending sign-in.** The gate does not read the settings of the password sign-in again. A pending sign-in lives 5 minutes, and an administrator who must stop it at once ends the sessions of the person, which changes the generation.
17. **The server refuses the settings that lock a local user out.** Next to an SSO provider, a password needs a second factor, and a person with no factor cannot enroll one at the sign-in. So the server refuses `mfa.enabled` together with `signIn.localPassword.enabled` at `"true"`, in the transaction of each change. The rule does not look at the providers, so it holds for a provider that comes later. When the database already holds the two values, for example after a restore, the server warns at the start and still takes other changes. With no value of its own, the password sign-in is off next to an SSO provider, so nobody is locked out. The change app-level-second-factor-totp removes the refusal when a person can enroll at the sign-in.
18. **A stored value of a declared setting that the server does not read is visible.** The start writes one warning for each one of the installation, and the settings API gives the reason in `ignoredReason`.

## Interaction with the fresh step

The change fresh-auth-enabled-setting makes the fresh step opt-in with the installation setting `freshAuthEnabled` (ADR 385 decisions 1 to 3). This change keeps the rule that ADR 385 sets. The two settings answer two different questions:

- `freshAuthEnabled` decides whether the server asks for a fresh step at all. With it off, token creation and secret reveal ask for no step, and `mfa.enabled` does not change that.
- `mfa.enabled` decides which factor satisfies a step that the server asks for. With `freshAuthEnabled` on and `mfa.enabled` on, only a step from POST /api/dustpan/v1/sign-in/second-factor inside the window satisfies the step for local and LDAP sign-in. A sign-in with a password only does not when the person has a factor, when `mfa.requireForAll` is on, or when an SSO provider exists (`sessionauth.CheckStep`).
- The turn of `freshAuthEnabled` from on to off always needs a fresh step. The turn of `mfa.enabled` from on to off needs one while `freshAuthEnabled` is on (ADR 385 decision 2).

The requirement `fresh-step` of this change applies when `mfa.enabled` and `freshAuthEnabled` are on.

## Structure

The pending sign-in is `session.PendingClaims`, sealed in a cookie. A session issues only through `session.Sessions.Start` after a valid second factor. The gate does not use `mfa.PendingStore`, and a later change removes the port and its table (ADR 297, consequences).

## Risks

- TOTP clock drift locks a person out.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler | Reject malformed factor input. | Send a malformed code; it is refused. |
| Service | Accept a TOTP code once. | Reuse a code; no session. |
| Service | Count a wrong factor on the person, apart from the step-up. | Lock the step-up, then sign in with a valid code; a session issues. |
| Service | Count each TOTP attempt before the code compare. | Send 20 wrong codes at the same time; no more than 10 compares and no session. |
| Store adapter | Keep digests and the sealed secret, never a plain code. | Read each row; no plain code. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
 participant P as Person
 participant S as Server
 P->>S: password
 S-->>P: pending
 P->>S: second factor
 S-->>P: session
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/mfa]
P2[internal/mfasvc]
P2 --> P1
```

States and transitions after this change:

```mermaid
stateDiagram-v2
 [*] --> Pending
 Pending --> Session: second factor ok
 Pending --> [*]: refused
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| correctness | 0 sessions issued from a reused TOTP code | sessions | second-factor check |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
 subgraph Client[Browser or CLI]
 C[console]
 end
 subgraph Server[Server]
 S[sign-in service]
 end
 subgraph Store[Store]
 M[mfa store]
 end
 C --> S
 S --> M
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| console to sign-in service | S | An attacker replays a TOTP code. | boundary check | Reject a code that is not 6 digits. | Send a malformed code; refused. |
| console to sign-in service | S | An attacker replays a TOTP code. | encode or contain | Compare the code in constant time. The store keeps the accepted time step (`TOTP.LastStep`) and no code. | Read the factor record; it holds no plain code. |
| console to sign-in service | S | An attacker replays a TOTP code. | limit | Count wrong factors on the person with `AddNameFailure` in the scope `factor`. | Send wrong codes past the limit; a valid code is refused under the lock. |
| console to sign-in service | S | An attacker replays a TOTP code. | authorize at point of use | Single-use check of the time step, with the rule of the `stepup` package (`AcceptStep`). | Reuse a code; no session. |
| console to sign-in service | S | An attacker replays a TOTP code. | fail closed | Deny on a store error and write an audit entry. | Fail the store during verify; no session and an audit entry. |

## Contracts

**session.PendingClaims**

- Invariant: A pending sign-in never authenticates a request.
- `Finish`: pre: The cookie opens, did not expire and has the stored generation. Post: A valid factor issues one session and clears the count of the person; a used code issues no session.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Second-factor check | TOTP code replayed | Use a new code. | No session issued. |
| Second-factor check | Factors locked after 10 wrong attempts | Use a passkey sign-in, wait 30 minutes, or ask an administrator for an unlock. | No session issued. |
| Second-factor check | Store error | Try again. | No session issued and an audit entry. |
