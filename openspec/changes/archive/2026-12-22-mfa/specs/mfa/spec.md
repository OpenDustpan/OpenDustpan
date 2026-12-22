## ADDED Requirements

### Requirement: require-mfa-password-signin

While built-in MFA is on, the server SHALL create a pending sign-in and no session for a correct local or LDAP password when the person has a factor, when require MFA is on, or when an SSO provider exists and the password sign-in is on. While a person with no factor cannot enroll one at the sign-in, the server SHALL refuse to turn require MFA on, in the settings API and at the start, and SHALL ignore a stored value that turns it on.

#### Scenario: Password only
- **WHEN** built-in MFA is on, require MFA is on and a person gives a correct password
- **THEN** the server answers 202, sets the pending cookie, creates a pending sign-in and issues no session

#### Scenario: Person with a factor, require MFA off
- **WHEN** built-in MFA is on, require MFA is off, and a person who has a factor gives a correct password
- **THEN** the server answers 202, sets the pending cookie, creates a pending sign-in and issues no session

#### Scenario: SSO provider next to the password sign-in
- **WHEN** an SSO provider exists, the password sign-in is on, built-in MFA is on, require MFA is off, and a person gives a correct password
- **THEN** the server answers 202, creates a pending sign-in and issues no session

#### Scenario: A change that would lock a local user out
- **WHEN** a change of the settings, in any order, leaves `mfa.enabled` on and `signIn.localPassword.enabled` at `"true"`, and the database did not hold both values before
- **THEN** the server answers 400 with the reason and changes nothing

#### Scenario: The static layer would lock a local user out
- **WHEN** the static layer sets one of the two settings, and both are then `"true"`
- **THEN** the server does not start and gives the reason

#### Scenario: A stored value that the server does not read
- **WHEN** the server starts with a stored `mfa.requireForAll` of `true`
- **THEN** it writes one warning to the log, and the settings API shows the value `false` with the reason in `ignoredReason`

### Requirement: sso-no-added-step

When a person signs in through an SSO provider, the server SHALL issue the session with no built-in second factor.

#### Scenario: SSO sign-in
- **WHEN** a person signs in through SSO
- **THEN** the server issues a session

### Requirement: fresh-step

While built-in MFA is on and the fresh step is on (`freshAuthEnabled`), when the last MFA step is older than the window, the server SHALL refuse token creation and the reveal of a secret with error code mfa.fresh-step-required.

#### Scenario: Stale step
- **WHEN** the step is older than the window
- **THEN** the server answers 403 and creates no token

#### Scenario: Password only
- **WHEN** a person with a second factor asks for a reveal in a session that started with a password only
- **THEN** the server answers 403 with the path of a new sign-in and shows no value

### Requirement: single-use-second-factor

When a person gives a second factor for a pending sign-in, the server SHALL accept a TOTP code one time only, with the single-use rule of the step-up TOTP factor.

#### Scenario: Valid code
- **WHEN** a person gives a valid TOTP code for a pending sign-in
- **THEN** the server issues a session and clears the count of the person

#### Scenario: Replayed code
- **WHEN** a person gives a TOTP code that the server already accepted
- **THEN** the server refuses it and issues no session

### Requirement: pending-bound-to-generation

A pending sign-in SHALL hold the session generation that the password check read. When the session generation of the person is another one at the second factor, the server SHALL refuse the second factor, issue no session and spend no recovery code.

#### Scenario: Password reset between the two steps
- **WHEN** a person gives a correct password, the password is reset, and a valid second factor arrives for the earlier pending sign-in
- **THEN** the server answers 401, issues no session and keeps each recovery code

### Requirement: count-before-compare

When a person gives a second factor for a pending sign-in, the server SHALL add 1 to the count of the person before it checks the factor. The count holds for every pending sign-in and every kind of factor. The attempt that takes the count to 10 SHALL lock the factors of the person for 30 minutes. While the lock holds, the server SHALL check no factor and give no passkey options. Only a session SHALL clear the count.

#### Scenario: Parallel guesses
- **WHEN** 30 requests with wrong TOTP codes for one person arrive at the same time, on one pending sign-in or on many
- **THEN** the server compares no more than 10 codes, locks the factors, writes one audit entry of the lock and issues no session

#### Scenario: Another kind of factor under the lock
- **WHEN** 10 wrong recovery codes locked the factors of a person, and the person gives a valid TOTP code
- **THEN** the server refuses it and issues no session

#### Scenario: Recovery code under the lock
- **WHEN** the factors of a person are locked and the person gives a good recovery code
- **THEN** the server refuses it and keeps the recovery code

#### Scenario: Count fails
- **WHEN** the count cannot be written
- **THEN** the server checks no factor, issues no session and appends an audit entry

### Requirement: pending-sign-in-is-a-cookie

The server SHALL keep a pending sign-in only in the sealed cookie `__Host-dustpan_pending`, for at most 5 minutes, and SHALL store no row for it.

#### Scenario: Copy of the cookie
- **WHEN** a copy of the cookie comes back with a factor that the server already accepted
- **THEN** the server refuses it and issues no session

### Requirement: second-factor-route

The server SHALL take the second factor of a pending sign-in on one route, POST /api/dustpan/v1/sign-in/second-factor, with the pending cookie of the browser. The body is JSON with a field `method` and no other field than the one that the method names. The server SHALL answer 204 with the session cookie for a valid factor, and 401 with one text for every other case.

- `method` `totp`: the field `code` holds 6 digits.
- `method` `recovery-code`: the field `code` holds one recovery code.
- `method` `passkey`: the field `response` holds the response of the authenticator.

POST /api/dustpan/v1/sign-in/second-factor/passkey-options takes the pending cookie and no body. It SHALL answer 200 with the request options of an assertion ceremony that is bound to the pending sign-in. It has the same checks, the same 401 answer and the same budget, and each call also spends one unit of the budget of the passkey starts.

A store that cannot answer gives 503 with the code `mfa.unavailable`, issues no session and spends no budget.

The 401 answer is {"code": 401, "message": "The second factor is not valid. Run `opendustpan status` and sign in again."}. The routes are public. A request with no pending cookie, an expired pending sign-in, a lock of the factors, an unknown method, or a field that the method does not name gets the 401 answer. Each failure spends one unit of the sign-in budget of the source address, and each refusal appends an audit entry.

#### Scenario: Valid TOTP code
- **WHEN** a person gives a valid TOTP code with a pending cookie
- **THEN** the server answers 204 with the session cookie and expires the pending cookie

#### Scenario: No pending cookie
- **WHEN** a request has no pending cookie
- **THEN** the server answers 401 and issues no session

#### Scenario: Wrong factors until the lock
- **WHEN** a person gives 10 wrong factors
- **THEN** a valid factor then gets the 401 answer until the lock ends