## MODIFIED Requirements

### Requirement: second-factor-route

The server SHALL take the second factor of a pending sign-in on one route, POST /api/dustpan/v1/sign-in/second-factor, with the pending cookie of the browser. The body is JSON with a field `method` and no other field than the one that the method names. The server SHALL answer 204 with the session cookie for a valid factor, and 401 with one text for every other case.

- `method` `totp`: the field `code` holds 6 digits.
- `method` `recovery-code`: the field `code` holds one recovery code.
- `method` `passkey`: the field `response` holds the response of the authenticator.

POST /api/dustpan/v1/sign-in/second-factor/passkey-options takes the pending cookie and no body. It SHALL answer 200 with the request options of an assertion ceremony that is bound to the pending sign-in. It has the same checks, the same 401 answer and the same budget. Each start with a valid pending sign-in also spends one unit of a budget of its own: 30 starts of the source address, with one more each 2 seconds. A start over this budget SHALL get 429, and one audit entry in a minute SHALL count such starts. The sign-in with a passkey SHALL NOT share this budget.

A store that cannot answer, or session keys that the server cannot read, give 503 with the code `mfa.unavailable`, issue no session and spend no budget.

The 401 answer is {"code": 401, "message": "The second factor is not valid. Run `opendustpan status` and sign in again."}. The routes are public. A request with no pending cookie, an expired pending sign-in, a lock of the factors, an unknown method, or a field that the method does not name gets the 401 answer. Each failure spends one unit of the sign-in budget of the source address, and each refusal appends an audit entry.

#### Scenario: Valid TOTP code
- **WHEN** a person gives a valid TOTP code with a pending cookie
- **THEN** the server answers 204 with the session cookie and expires the pending cookie

#### Scenario: No pending cookie
- **WHEN** a request has no pending cookie
- **THEN** the server answers 401 and issues no session

#### Scenario: Session keys that the server cannot read
- **WHEN** a request has a pending cookie and the server cannot read the session keys
- **THEN** the server answers 503, spends no budget and writes at most one audit entry in a minute for the address

#### Scenario: Too many starts of a passkey
- **WHEN** a person with a valid pending sign-in starts more passkey ceremonies than the budget allows
- **THEN** the server answers 429, and a break-glass account of the same address still signs in with its passkey

#### Scenario: Wrong factors until the lock
- **WHEN** a person gives 10 wrong factors
- **THEN** a valid factor then gets the 401 answer until the lock ends
