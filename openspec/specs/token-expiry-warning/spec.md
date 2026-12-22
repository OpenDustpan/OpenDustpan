# token-expiry-warning Specification

## Purpose
A person can find active access tokens that expire within 14 days. The console uses the warning and days left from the personal token list. If the list fails to load, the console shows the error. A namespace can also get a notification before a token of one of its service principals expires.

## Requirements

### Requirement: own-list-feeds-the-console-banner

The own token list SHALL answer the tokens that expire within the warning window when the caller sends `status=expiring`, each with `expiresInDays` and `expiryWarning` from the server clock, so that the console can show a banner from that one route.

#### Scenario: expiring tokens
- **WHEN** a person has one token that expires in 10 days and one that expires in 60 days, and reads the own list with `status=expiring`
- **THEN** the answer holds the first token with `expiryWarning` soon and not the second

#### Scenario: no total
- **WHEN** the own list has a next page
- **THEN** the answer holds `nextPageToken` and the console shows "at least" with the count of the page

### Requirement: console-banner-fails-closed

The console SHALL show the banner only from a response that passes its runtime check, and SHALL show the error state when the load fails.

#### Scenario: failed load
- **WHEN** the own list answers 400 or a body that fails the check
- **THEN** the page shows the error state and no banner

### Requirement: A namespace gets a warning before a service token expires

For each active access token of an active service principal of a namespace, the server SHALL append one `service-token.expiry-warning` in the scope of that namespace for each expiry time and each warning level that the token did not have at its creation. The warning SHALL name the token and the service principal, and SHALL hold no secret, digest or prefix of a secret.

#### Scenario: A token expires in 5 days
- **WHEN** a token of a service principal of a namespace expires in 5 days and the check runs two times
- **THEN** the outbox holds one warning with the level `soon` in the scope of the namespace

#### Scenario: A token with no warning
- **WHEN** a token is revoked, disabled or replaced, its principal is disabled or belongs to no namespace, or a client got the token by an exchange
- **THEN** the check writes no warning for it

#### Scenario: A short token
- **WHEN** a token had the level `imminent` already when a pipeline made it
- **THEN** the check writes no warning for that level

#### Scenario: One namespace takes no warning
- **WHEN** the append for one namespace fails
- **THEN** the check writes the warnings of the other tokens, and the run fails at its end

### Requirement: Only a person who can list the tokens receives the warning

The server SHALL send a `service-token.expiry-warning` for a subscription only when the creator of the subscription has `namespace:read` and `namespace:manage-principal-tokens` on the namespace.

#### Scenario: A creator with read access only
- **WHEN** the creator of a subscription can read the namespace and cannot list the tokens of its service principals
- **THEN** the subscription gets no warning
