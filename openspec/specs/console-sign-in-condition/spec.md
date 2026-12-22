# console-sign-in-condition Specification

## Purpose
The server names the condition that decides whether an installation has a console sign-in: a provider, the dev sign-in or the stored sign-in, or one of four causes of none. The capabilities document, the local-user policy, the answers of the password routes and the audit log show that condition, so a person can see why a sign-in or a fresh step is not there. It does not cover how each sign-in method works.

## Requirements

### Requirement: The server names the condition of its console sign-in

The server SHALL compute one console sign-in condition at start. The conditions `provider`, `dev` and `stored` SHALL turn the console sign-in on. Without a provider or the dev sign-in, the server SHALL check the causes of no sign-in in this order and keep the first that applies: `store-keeps-no-providers`, `store-keeps-no-sessions`, `no-public-url`, `public-url-not-usable`.

#### Scenario: A store with no sessions and a valid public URL
- **WHEN** the server starts with an https public URL and a store that keeps no console sessions
- **THEN** the condition is `store-keeps-no-sessions`

#### Scenario: No public URL
- **WHEN** the server starts with the built-in store and no public URL
- **THEN** the condition is `no-public-url`

### Requirement: The capabilities document shows the console sign-in

The capabilities document SHALL show a caller with the action `caller:read` the field `consoleSignIn` with `configured` and `condition`. It SHALL show the field to no caller without a credential.

#### Scenario: An administrator reads the capabilities
- **WHEN** an administrator reads `GET /api/dustpan/v1/capabilities` on a server with no public URL
- **THEN** the answer holds `"consoleSignIn":{"configured":false,"condition":"no-public-url"}`

### Requirement: The local-user policy and the password routes name the cause

Without a console sign-in, the local-user policy SHALL show `enabled: false` with the cause as `enabledSource`. The redeem and password sign-in routes SHALL answer 403 with the error code of the cause (`local-user.public-url-required`, `local-user.public-url-not-usable`, `local-user.store-keeps-no-sessions` or `local-user.store-keeps-no-providers`) and a message that names the one change that helps. The denied audit entry SHALL name the cause. The local-user service and the HTTP handler SHALL refuse to start with a condition that is empty, unknown or that does not match the sign-in.

#### Scenario: A password sign-in on a store with no providers
- **WHEN** a person signs in with a password on a server whose store keeps no sign-in providers
- **THEN** the server answers 403 with `local-user.store-keeps-no-providers` and the audit reason names `store-keeps-no-providers`

### Requirement: A skipped fresh step has a record

When a change of a setting needs a fresh step and the installation has no console sign-in, the server SHALL apply the change without the step and SHALL add to its audit entry the change `freshStep` with the value `not asked: the installation has no console sign-in: <condition>`. A change that needs no step, and a change on an installation with a console sign-in, SHALL have no such change.

#### Scenario: An access token turns the fresh step off with no console sign-in
- **WHEN** an access token changes `freshAuthEnabled` from on to off on a server with no public URL
- **THEN** the change applies and its audit entry holds `freshStep` with `not asked: the installation has no console sign-in: no-public-url`
