## MODIFIED Requirements

### Requirement: One answer for each refusal

The server SHALL answer one identical `401 sign-in.failed` for a wrong password, an
unknown user, a locked name or person, a disabled person, an unknown provider and an
OIDC provider ID. Each SHALL spend one unit of the password
budget of the source address. A body that is not valid SHALL answer `400
request.body-invalid`. A full budget SHALL answer `429` before the body is read. A
directory that does not answer SHALL give `503 sign-in.unavailable` and spend nothing.

#### Scenario: Wrong password
- **WHEN** the directory refuses the password
- **THEN** the answer is `401 sign-in.failed` and the audit entry holds the real reason

#### Scenario: Full budget
- **WHEN** the budget of the source address is full
- **THEN** the answer is `429` and no connection to the directory opens

### Requirement: A request of another site is refused

The route MUST call `SignInFromBody` before the budget and before any store or
directory call. The media type SHALL be `application/json`. An `Origin` header, when
present, SHALL be an allowed console origin. A `Sec-Fetch-Site: cross-site` header SHALL
refuse the request. The answer SHALL be the one of the capability `sign-in-origin`, the
same for a configured and for an unknown provider.

#### Scenario: Text/plain from another site with the right password
- **WHEN** a page of another site sends the body as `text/plain`
- **THEN** the answer is `403 sign-in.other-site`, no cookie is set, no budget is spent and no connection to the directory opens
