## ADDED Requirements

### Requirement: The sign-in request is in a sealed cookie

The start of a sign-in through a redirect SHALL seal its request into the cookie `__Host-dustpan_signin`, with `SameSite=Lax` and a life of 10 minutes. The server SHALL store no sign-in request. The cookie SHALL hold the SHA-256 digest of the state and never the state.

#### Scenario: Start and callback
- **WHEN** a browser starts a sign-in and comes back from the identity provider with its cookie
- **THEN** the server signs the person in, deletes the cookie and redirects to the return path of the start

#### Scenario: Return path that does not fit
- **WHEN** a start names a return path over 1024 bytes, or one that does not fit in the sealed cookie
- **THEN** the answer is 400 and sets no cookie

#### Scenario: Key ring that fails at the start
- **WHEN** the key ring cannot seal
- **THEN** the start fails and sets no cookie

### Requirement: A callback finishes only its own sign-in

The callback SHALL compare the digest of the `state` query parameter with the digest in the cookie in constant time. It SHALL refuse a difference, another provider, and a cookie that is missing, changed or expired. It SHALL answer 400, start no session and write an audit entry with the reason.

#### Scenario: Cookie of another sign-in
- **WHEN** a callback carries the cookie of another start
- **THEN** the answer is 400 and the audit entry has the reason `callback does not match the sign-in request`

#### Scenario: Callback sent twice
- **WHEN** a copy of the callback URL and of the cookie comes again after the sign-in
- **THEN** the identity provider refuses the used code, the answer is 400 and no session starts

#### Scenario: Key ring that fails at the callback
- **WHEN** the key ring cannot open the cookie
- **THEN** the callback is refused

### Requirement: Callbacks stay in the sign-in budget

The callback SHALL take one unit of the sign-in budget of the client address before it calls the identity provider. It SHALL give the unit back when the sign-in works, and SHALL keep it when the sign-in fails.

#### Scenario: Many callbacks at once
- **WHEN** an address sends more callbacks at once than its budget holds, and each has a wrong code
- **THEN** the callbacks in the budget reach the identity provider, at most 4 others at a time wait 1 second and then reach it, and each other one gets 429

#### Scenario: Sign-ins that work
- **WHEN** an address finishes more sign-ins than its budget holds, and each one works
- **THEN** no callback is refused for the budget
