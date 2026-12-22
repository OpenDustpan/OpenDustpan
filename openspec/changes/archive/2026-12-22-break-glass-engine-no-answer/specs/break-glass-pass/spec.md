## MODIFIED Requirements

### Requirement: Issue a pass to the person of the refused write

When a person asks for a pass with `POST /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}/break-glass` and a reason, the server SHALL issue one pass for the person, the unit and the operation kind of the decision record. The server SHALL store the pass and an audit entry of the kind `override` in one transaction. The entry SHALL name the reason, the pass, the record, the operation kind and each gate in error, and each of them that nobody evaluated.

#### Scenario: Pass for an own refused write
- **WHEN** the person of a state write that gates in error refused asks with a console session, a fresh sign-in, a reason and the action `namespace:break-gate-error`
- **THEN** the server answers 201 with the pass and its expiry

#### Scenario: Record of another person
- **WHEN** the record does not exist, is of another namespace, is not the record of a state write or names another person
- **THEN** the server answers 404 with `gate.not-found` and issues no pass

#### Scenario: Write that a gate denied
- **WHEN** gates in error are not the only reason of the refusal, for example a gate denied the write, a gate needs an approval, a message did not render or the server did not trust the answer of the engine
- **THEN** the server answers 409 with `gate.not-in-error` and issues no pass

#### Scenario: No console session
- **WHEN** an access token, an agent or a service asks for a pass
- **THEN** the server answers 403 with `mfa.fresh-step-required`, issues no pass and writes a denied audit entry

#### Scenario: Old sign-in
- **WHEN** the sign-in of the console session is older than the fresh authentication window, whatever the setting `freshAuthEnabled` says
- **THEN** the server answers 401 with `mfa.fresh-step-required` and the path that starts a new sign-in

#### Scenario: The engine did not answer
- **WHEN** the engine did not answer, and no deny, approval or missing state fact stopped the write
- **THEN** the server answers 201 with a pass whose `unansweredGates` is `true`
