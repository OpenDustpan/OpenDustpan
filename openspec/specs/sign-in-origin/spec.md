# sign-in-origin Specification

## Purpose
The public sign-in routes of the console refuse a request that a page of another site can send, so that no page of another site signs a browser in to an account of the attacker. The check reads the media type, the `Origin` header and the `Sec-Fetch-Site` header. It does not replace the checks of each sign-in method, such as the password, the one-time code or the response of the authenticator.

## Requirements

### Requirement: Every public sign-in route refuses a request of another site

Each public POST route that starts a console session or a sign-in ceremony SHALL refuse a request that a page of another site can send, before any budget, body read or store call. A route that reads a body SHALL need the media type `application/json`. Each route SHALL refuse an `Origin` header that is not an allowed origin of the console, and a `Sec-Fetch-Site` header with the value `cross-site`. A route with no body SHALL read no media type. A refusal SHALL spend no budget unit, SHALL not spend a one-time code or end a ceremony, SHALL set no cookie, and SHALL write a denied audit entry with a fixed route subject. A request with neither header and, where the route reads a body, the JSON media type SHALL pass the check. The start and the callback of a sign-in with an identity provider are GET requests that the browser sends as a navigation, and the callback comes from the site of the identity provider. They do not run this check: the state of the sign-in and its cookie protect them.

#### Scenario: A text/plain dev sign-in of another site
- **WHEN** a page of another site sends the right one-time code to `POST /api/dustpan/v1/sign-in/dev-code` as `text/plain`
- **THEN** the server answers 403 with the code `sign-in.other-site`, sets no cookie, spends no failure, keeps the code good and writes a denied audit entry with the subject `sign-in:dev`

#### Scenario: A passkey start of another site
- **WHEN** a request with a foreign `Origin` header reaches `POST /api/dustpan/v1/sign-in/passkey/begin`
- **THEN** the server answers 403 with the code `sign-in.other-site`, stores no challenge, spends no budget unit and writes a denied audit entry with the subject `sign-in:passkey`

#### Scenario: A passkey end of another site
- **WHEN** a request of another site carries a valid response to `POST /api/dustpan/v1/sign-in/passkey/finish`
- **THEN** the server answers 403 with the code `sign-in.other-site`, sets no cookie, spends no failure, and the same response of the console signs in afterwards

#### Scenario: A passkey start with no body from curl
- **WHEN** a client that is not a browser sends `POST /api/dustpan/v1/sign-in/passkey/begin` with no body and no media type
- **THEN** the server answers 200 with the request options

### Requirement: A refusal of the origin check names its cause

A request of another site SHALL get 403 with the code `sign-in.other-site`, and a request that only lacks the JSON media type SHALL get 415 with the code `request.content-type-unsupported`, on every public sign-in route. The answer SHALL tell the caller to open the server at its public URL, and SHALL not name that URL or a header of the request. The audit entry and the log of the server SHALL name the public URL. A refusal of one cause SHALL not hide the audit entry of the other cause.

#### Scenario: The right password from an address that is not the public URL
- **WHEN** a client sends the right user name and password to `POST /api/dustpan/v1/sign-in/password` with an `Origin` that is not the public URL or an allowed origin
- **THEN** the server answers 403 with the code `sign-in.other-site` and the text "Open the server at its public URL.", and the denied audit entry with the subject `sign-in:local` names the public URL

#### Scenario: The right password with another media type
- **WHEN** a client that is not a browser sends the right user name and password as `application/x-www-form-urlencoded`
- **THEN** the server answers 415 with the code `request.content-type-unsupported`, spends no budget unit and writes a denied audit entry whose reason says that the request is not JSON

#### Scenario: A request that is not JSON comes before a request of another site
- **WHEN** a client sends a request that is not JSON and then a request of another site to the same route in one minute
- **THEN** the server writes one denied audit entry for each of the two causes, and the entry of the other site names the public URL

#### Scenario: A flood of requests of another site
- **WHEN** a client sends 50 requests of another site in one minute
- **THEN** the server writes one denied audit entry for that client and one log line in that minute
