# local-server-guide Specification

## Purpose

The guide shows how to start a local HTTPS server with SQLite and get a token, a session and a CSRF value for the examples. It does not cover production deployments.

## Requirements

### Requirement: Start a local server from a guide page

The guides SHALL link one page that shows how to start a local HTTPS server on SQLite, how to set `$SERVER` and `$TOKEN`, and how to get a console session and `$CSRF` for a command that needs a fresh sign-in, and a test SHALL run each command of the page.

#### Scenario: Reader follows the page

- **WHEN** a reader runs each command of "Start a local server for these guides" in order
- **THEN** the server answers the ready probe, the first administrator is made, and the redeem answers the role `site-administrator`

#### Scenario: A command of the page breaks

- **WHEN** a command of the page fails, for example the redeem with a wrong CSRF value
- **THEN** `TestLocalServerGuideCommands` fails
